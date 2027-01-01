#!/usr/bin/env bash
# pg-image-step_test.sh — the bundled Postgres image step (GitHub #1194;
# postgres image pin design §2.2, §2.6), with podman stubbed: no container,
# no database. Found at: production (2026-12-20, a recreate on a newer glibc
# needed a collation rebuild by hand, #1101). Lower because: the step's
# decisions (what to recreate, rebuild, refresh, and when to stop) are what
# went wrong by hand; the stub drives each branch.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail=0; check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }

# A compose dir with the pinned image line, as deps.compose.yaml has it.
mkdir -p "$tmp/compose"
cat > "$tmp/compose/deps.compose.yaml" <<'EOF'
services:
  postgres:
    image: ${VORNIK_PG_IMAGE:-docker.io/pgvector/pgvector@sha256:new}
    environment:
      PGDATA: /var/lib/postgresql/data/pgdata
volumes:
  vornik-postgres-data:
    name: vornik-postgres-data
EOF

# The stub: logs each call; answers from STUB_* variables.
cat > "$tmp/podman" <<'EOF'
#!/usr/bin/env bash
echo "$*" >> "$STUB_LOG"
case "$1" in
  inspect) case "$*" in
             *Config.Env*) printf 'PATH=/usr/bin\nPOSTGRES_PASSWORD=%s\nPOSTGRES_USER=appuser\nPOSTGRES_DB=appdb\nPGDATA=%s\n' "s3cret pa\$s" "${STUB_PGDATA:-/var/lib/postgresql/data/pgdata}" ;;
             *Mounts*) echo "${STUB_VOLUME:-vornik-postgres-data}" ;;
             *) cat "$STUB_LOG.image" 2>/dev/null || echo "${STUB_RUNNING:-sha-old}" ;;
           esac ;;
  # The container set aside, and put back.
  rename) if [ "$2" = vornik-postgres ]; then : > "$STUB_LOG.aside"; : > "$STUB_LOG.image"
          elif [ -n "${STUB_NO_WAY_BACK:-}" ]; then exit 1
          else rm -f "$STUB_LOG.aside"; echo "${STUB_RUNNING:-sha-old}" > "$STUB_LOG.image"; fi ;;
  port) echo 127.0.0.1:5999 ;;
  image) [ -n "${STUB_PINNED_ID:-}" ] && echo "$STUB_PINNED_ID" || exit 1 ;;
  pull) [ "${STUB_PULL:-ok}" = ok ] || exit 1; echo pulled >> "$STUB_STATE" ;;
  tag) ;;
  compose) # As deps.compose.yaml does, this refuses an install without the password.
           if [ -z "${POSTGRES_PASSWORD:-}" ] && ! grep -qs '^POSTGRES_PASSWORD=' .env; then
             echo "RuntimeError: set POSTGRES_PASSWORD in deployments/podman/.env" >&2; exit 1; fi
           echo "values ${POSTGRES_PASSWORD:-} ${POSTGRES_USER:-} ${POSTGRES_DB:-} ${POSTGRES_BIND:-}:${POSTGRES_PORT:-}" >> "$STUB_LOG"
           [ "$4" != config ] || exit "${STUB_RENDER:-0}"
           if [ -n "${STUB_RECREATE_SAYS:-}" ]; then echo "podman run -e POSTGRES_PASSWORD=$POSTGRES_PASSWORD: $STUB_RECREATE_SAYS $POSTGRES_PASSWORD" >&2
             [ -z "${STUB_GONE:-}" ] || : > "$STUB_LOG.image"; exit 1; fi
           if [ "${STUB_RECREATE:-ok}" != ok ] && [[ "$VORNIK_PG_IMAGE" != localhost/* ]]; then exit 1; fi
           echo "recreate $VORNIK_PG_IMAGE" >> "$STUB_LOG"
           # STUB_FOREIGN: a container compose did not create is only started.
           if [ -n "${STUB_FOREIGN:-}" ] && [ ! -e "$STUB_LOG.aside" ]; then exit 0; fi
           if [ -n "${STUB_FOREIGN_FAILS:-}" ]; then echo "no space left" >&2; exit 1; fi
           case "$VORNIK_PG_IMAGE" in localhost/*) echo "${STUB_RUNNING:-sha-old}" ;; *) echo sha-new ;; esac > "$STUB_LOG.image" ;;
  exec)
    shift; shift # exec <container>
    [ "$1" = pg_isready ] && exit 0
    sql="${*: -1}"
    case "$sql" in
      *"datname = 'template0'"*) [ "${STUB_T0:-moved}" = moved ] && echo 1 ;;
      *pg_database_collation_actual_version*) [ -n "${STUB_FAIL_LIST:-}" ] && exit 1; printf '%s\n' ${STUB_MISMATCH:-} ;;
      *"FROM pg_index"*) printf '%s\n' public.idx_a public.idx_b ;;
      "REINDEX INDEX"*) [ -n "${STUB_FAIL_REINDEX:-}" ] && exit 1; : ;;
      *"WHERE datallowconn ORDER BY 1") printf 'postgres\nappdb\n' ;;
      *pg_extension*) [[ "$*" == *" -d appdb "* ]] && echo 1 ;;
      *) : ;;
    esac ;;
esac
exit 0
EOF
chmod +x "$tmp/podman"
export PG_IMAGE_STEP_PODMAN="$tmp/podman"

# Same image: nothing.
STUB_LOG="$tmp/same.log"; : > "$STUB_LOG"; mkdir -p "$tmp/same.bk"
STUB_LOG="$tmp/same.log" STUB_RUNNING=sha-new STUB_PINNED_ID=sha-new bash "$here/pg-image-step.sh" "$tmp/compose" "$tmp/same.bk" >/dev/null 2>&1; rc=$?
check "same image: exit 0" "[ $rc = 0 ]"
check "same image: nothing recreated" "! grep -q '^compose' $tmp/same.log"

# A new image: recreate postgres only, rebuild, refresh, extension, keep the old.
: > "$tmp/new.log"; mkdir -p "$tmp/new.bk"; : > "$tmp/new.bk/STATE.txt"
STUB_LOG="$tmp/new.log" STUB_RUNNING=sha-old STUB_PINNED_ID=sha-new STUB_MISMATCH=appdb bash "$here/pg-image-step.sh" "$tmp/compose" "$tmp/new.bk" >/dev/null 2>&1; rc=$?
check "new image: exit 0" "[ $rc = 0 ]"
check "new image: only the postgres service recreated, on the pin" "grep -q 'compose -f deps.compose.yaml up -d --no-deps --force-recreate postgres' $tmp/new.log && grep -q 'recreate docker.io/pgvector/pgvector@sha256:new' $tmp/new.log"
check "new image: both affected indexes rebuilt in appdb" "[ \$(grep -c 'REINDEX INDEX public.idx_' $tmp/new.log) = 2 ]"
check "new image: appdb's collation version refreshed after its rebuild" "grep -n 'REINDEX INDEX public.idx_b' $tmp/new.log | cut -d: -f1 | { read r; grep -n 'REFRESH COLLATION VERSION' $tmp/new.log | grep appdb | cut -d: -f1 | { read f; [ \"\$f\" -gt \"\$r\" ]; }; }"
check "new image: template0 refreshed" "grep -q 'template0 REFRESH COLLATION VERSION' $tmp/new.log"
check "new image: the extension updated where it exists" "grep -q -- '-d appdb.*ALTER EXTENSION vector UPDATE' $tmp/new.log"
check "new image: the old image is kept and recorded" "grep -q '^tag sha-old localhost/vornik-postgres-previous:' $tmp/new.log && grep -q '^pg_image_previous=sha-old' $tmp/new.bk/STATE.txt"

# template0 records no version (NULL, as initdb leaves it): not refreshed,
# since Postgres refuses that ("invalid collation version change").
: > "$tmp/t0.log"; mkdir -p "$tmp/t0.bk"; : > "$tmp/t0.bk/STATE.txt"
STUB_LOG="$tmp/t0.log" STUB_RUNNING=sha-old STUB_PINNED_ID=sha-new STUB_MISMATCH=appdb STUB_T0=null bash "$here/pg-image-step.sh" "$tmp/compose" "$tmp/t0.bk" >/dev/null 2>&1; rc=$?
check "template0 without a version: exit 0, not refreshed" "[ $rc = 0 ] && ! grep -q 'template0 REFRESH' $tmp/t0.log"

# A re-run after a rebuild that failed part-way (exit 11): already on the
# pin, appdb still flagged. It must continue the rebuild without recreating
# (code review 73e9 F1: it used to stop at "already on the pinned image").
: > "$tmp/rerun.log"; mkdir -p "$tmp/rerun.bk"; : > "$tmp/rerun.bk/STATE.txt"
STUB_LOG="$tmp/rerun.log" STUB_RUNNING=sha-new STUB_PINNED_ID=sha-new STUB_MISMATCH=appdb bash "$here/pg-image-step.sh" "$tmp/compose" "$tmp/rerun.bk" >/dev/null 2>&1; rc=$?
check "re-run after a part-done rebuild: exit 0" "[ $rc = 0 ]"
check "re-run: nothing recreated" "! grep -q '^compose' $tmp/rerun.log"
check "re-run: appdb's indexes rebuilt and its version refreshed" "[ \$(grep -c 'REINDEX INDEX public.idx_' $tmp/rerun.log) = 2 ] && grep -q '\"appdb\" REFRESH COLLATION VERSION' $tmp/rerun.log"

# A re-run that cannot list the flagged databases: exit 11, nothing rebuilt
# (re-review 2e85 finding 1: it used to exit 0 and let the update finish).
: > "$tmp/rl.log"; mkdir -p "$tmp/rl.bk"
STUB_LOG="$tmp/rl.log" STUB_RUNNING=sha-new STUB_PINNED_ID=sha-new STUB_FAIL_LIST=1 bash "$here/pg-image-step.sh" "$tmp/compose" "$tmp/rl.bk" >/dev/null 2>&1; rc=$?
check "re-run, listing fails: exit 11, nothing rebuilt" "[ $rc = 11 ] && ! grep -q 'REINDEX' $tmp/rl.log"

# Air-gapped: the pin is not local and cannot be pulled.
: > "$tmp/air.log"; mkdir -p "$tmp/air.bk"
STUB_LOG="$tmp/air.log" STUB_STATE="$tmp/air.state" STUB_RUNNING=sha-old STUB_PINNED_ID='' STUB_PULL=no bash "$here/pg-image-step.sh" "$tmp/compose" "$tmp/air.bk" >/dev/null 2>&1; rc=$?
check "air-gapped: exit 0, skipped" "[ $rc = 0 ] && ! grep -q '^compose' $tmp/air.log"

# The recreate fails: back to the old image, exit 10, nothing rebuilt.
: > "$tmp/rf.log"; mkdir -p "$tmp/rf.bk"; : > "$tmp/rf.bk/STATE.txt"
STUB_LOG="$tmp/rf.log" STUB_RUNNING=sha-old STUB_PINNED_ID=sha-new STUB_RECREATE=no STUB_MISMATCH=appdb bash "$here/pg-image-step.sh" "$tmp/compose" "$tmp/rf.bk" >/dev/null 2>&1; rc=$?
check "recreate fails: exit 10" "[ $rc = 10 ]"
check "recreate fails: recreated on the previous tag" "grep -q 'recreate localhost/vornik-postgres-previous:' $tmp/rf.log"
check "recreate fails: nothing rebuilt" "! grep -q 'REINDEX' $tmp/rf.log"

# A REINDEX fails: exit 11, and that database is not refreshed.
: > "$tmp/ri.log"; mkdir -p "$tmp/ri.bk"; : > "$tmp/ri.bk/STATE.txt"
STUB_LOG="$tmp/ri.log" STUB_RUNNING=sha-old STUB_PINNED_ID=sha-new STUB_MISMATCH=appdb STUB_FAIL_REINDEX=1 bash "$here/pg-image-step.sh" "$tmp/compose" "$tmp/ri.bk" >/dev/null 2>&1; rc=$?
check "rebuild fails: exit 11" "[ $rc = 11 ]"
check "rebuild fails: appdb's collation version not refreshed" "! grep -q 'appdb.*REFRESH COLLATION\|\"appdb\" REFRESH' $tmp/ri.log"

# GitHub #1689 (2026-12-30): an install without deployments/podman/.env. The
# compose file needs POSTGRES_PASSWORD, so the recreate failed after the
# service had stopped, its message went to /dev/null, and the rollback failed
# the same way. The values come from the running container now.
step() { # step <name> <args...>: a run with its own log, output and backup
  n=$1; shift; : > "$tmp/$n.log"; mkdir -p "$tmp/$n.bk"; : > "$tmp/$n.bk/STATE.txt"
  STUB_LOG="$tmp/$n.log" STUB_RUNNING="${RUNNING:-sha-old}" STUB_PINNED_ID=sha-new bash "$here/pg-image-step.sh" "$@" >"$tmp/$n.out" 2>&1; rc=$?
}
unset POSTGRES_PASSWORD POSTGRES_USER POSTGRES_DB POSTGRES_BIND POSTGRES_PORT
step noenv "$tmp/compose" "$tmp/noenv.bk"
check "no .env: the running container's values are used" "[ $rc = 0 ] && grep -q '^values s3cret pa.s appuser appdb 127.0.0.1:5999' $tmp/noenv.log"
check "no .env: the password is not printed" "! grep -q s3cret $tmp/noenv.out"

# What the install sets itself wins.
printf 'POSTGRES_PASSWORD=from-file\nPOSTGRES_PORT=6000\n' > "$tmp/compose/.env"
step dotenv "$tmp/compose" "$tmp/dotenv.bk"
check "a .env keeps its values, except the address in use" "[ $rc = 0 ] && grep -q '^values  appuser appdb 127.0.0.1:5999$' $tmp/dotenv.log"
# #1690, found by a real upgrade: the installer left the default port in .env.
check "another port in .env does not move the database, and is named" "grep -q 'POSTGRES_PORT=6000, but vornik-postgres uses 5999' $tmp/dotenv.out"
rm -f "$tmp/compose/.env"

# --check, before the service stops: renders, changes nothing.
step ck --check "$tmp/compose"
check "check: exit 0, rendered, nothing recreated" "[ $rc = 0 ] && grep -q '^compose .* config' $tmp/ck.log && ! grep -q 'up -d' $tmp/ck.log && ! grep -q '^tag' $tmp/ck.log"
STUB_RENDER=1 step ckbad --check "$tmp/compose"
check "check: a file that does not render is refused" "[ $rc = 12 ]"
RUNNING=sha-new STUB_RENDER=1 step cksame --check "$tmp/compose"
check "check: on the pin already, compose is not needed" "[ $rc = 0 ] && ! grep -q '^compose' $tmp/cksame.log"
STUB_VOLUME=other-data step ckvol --check "$tmp/compose"
check "check: data in another volume is refused, both named" "[ $rc = 12 ] && grep -q 'other-data' $tmp/ckvol.out && grep -q 'vornik-postgres-data' $tmp/ckvol.out"

# A container that this compose project did not create: compose starts it again
# and reports success. Found by the test with a real container.
STUB_FOREIGN=1 step foreign "$tmp/compose" "$tmp/foreign.bk"
check "a foreign container is replaced, then rebuilt" "[ $rc = 0 ] && grep -q '^stop .*vornik-postgres' $tmp/foreign.log && grep -q '^rm vornik-postgres-before-' $tmp/foreign.log && [ \"\$(cat $tmp/foreign.log.image)\" = sha-new ]"
STUB_FOREIGN=1 STUB_FOREIGN_FAILS=1 step putback "$tmp/compose" "$tmp/putback.bk"
check "a foreign container that cannot be replaced is put back and started" "[ $rc = 10 ] && grep -q '^rename vornik-postgres-before-.* vornik-postgres$' $tmp/putback.log && grep -q '^start vornik-postgres$' $tmp/putback.log && grep -q 'no space left' $tmp/putback.out && grep -q 'the old image is running again' $tmp/putback.out"
STUB_FOREIGN=1 STUB_FOREIGN_FAILS=1 STUB_NO_WAY_BACK=1 step stuck "$tmp/compose" "$tmp/stuck.bk"
check "a container that cannot get its name back: exit 10, said that no database runs" "[ $rc = 10 ] && grep -q 'NO DATABASE IS RUNNING' $tmp/stuck.out"
# The right volume, another folder in it: Postgres would start empty (review d54f).
STUB_PGDATA=/var/lib/postgresql/data step pgdata --check "$tmp/compose"
check "check: data in another folder of the volume is refused" "[ $rc = 12 ] && grep -q 'PGDATA' $tmp/pgdata.out"
STUB_VOLUME=other-data step movvol "$tmp/compose" "$tmp/movvol.bk"
check "data in another volume: exit 10, nothing touched" "[ $rc = 10 ] && ! grep -qE '^(compose|rm|tag)' $tmp/movvol.log"

# A failed recreate says why, without the password, and the printed rollback
# runs on an install without a .env.
STUB_RECREATE_SAYS="port is taken" step kept "$tmp/compose" "$tmp/kept.bk"
check "recreate fails, the old container still runs: exit 10, said so" "[ $rc = 10 ] && grep -q 'the old image is running again' $tmp/kept.out"
STUB_GONE=1 STUB_RECREATE_SAYS="port is taken" step why "$tmp/compose" "$tmp/why.bk"
check "recreate fails: compose's reason is shown" "[ $rc = 10 ] && grep -q 'port is taken' $tmp/why.out"
check "recreate fails: no password in the output" "! grep -q s3cret $tmp/why.out"
check "recreate fails: the kept values are private" "[ \"\$(stat -c %a $tmp/why.bk/postgres.env)\" = 600 ]"
cmd=$(sed -n 's/.*could not go back by itself; run: //p' "$tmp/why.out")
mkdir -p "$tmp/path"; ln -sf "$tmp/podman" "$tmp/path/podman"; : > "$tmp/rb.log"
(cd / && STUB_LOG="$tmp/rb.log" PATH="$tmp/path:$PATH" bash -c "$cmd"); rc=$?
check "the printed rollback works without a .env" "[ $rc = 0 ] && grep -q 'recreate localhost/vornik-postgres-previous:' $tmp/rb.log && grep -q '^values s3cret pa.s appuser' $tmp/rb.log"
exit $fail
