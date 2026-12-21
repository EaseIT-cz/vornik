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
EOF

# The stub: logs each call; answers from STUB_* variables.
cat > "$tmp/podman" <<'EOF'
#!/usr/bin/env bash
echo "$*" >> "$STUB_LOG"
case "$1" in
  inspect) echo "${STUB_RUNNING:-sha-old}" ;;
  image) [ -n "${STUB_PINNED_ID:-}" ] && echo "$STUB_PINNED_ID" || exit 1 ;;
  pull) [ "${STUB_PULL:-ok}" = ok ] || exit 1; echo pulled >> "$STUB_STATE" ;;
  tag) ;;
  compose) if [ "${STUB_RECREATE:-ok}" != ok ] && [[ "$VORNIK_PG_IMAGE" != localhost/* ]]; then exit 1; fi
           echo "recreate $VORNIK_PG_IMAGE" >> "$STUB_LOG" ;;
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
exit $fail
