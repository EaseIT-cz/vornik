#!/usr/bin/env bash
# pg-image-step_container_test.sh — the database image step against a real
# Postgres container on an install without deployments/podman/.env (GitHub
# #1689, found at production 2026-12-30). Needs podman, a compose provider and
# the network; without a compose provider it FAILS, it does not skip.
#
# Every name is this run's own: container, volume, compose project, port. It
# never names vornik-postgres or vornik-postgres-data, which may be a live
# installation's on this host.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
own="pgstep-test-$$-$RANDOM"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/$own.XXXXXX")
old=docker.io/pgvector/pgvector:0.8.0-pg16 # Debian 12: an older glibc, as the incident's
secret="pw-$RANDOM\$x y"
cleanup() {
  podman ps -a --format '{{.Names}}' | grep "^$own-before-" | xargs -r podman rm -f >/dev/null 2>&1 || true
  podman rm -f -v "$own" >/dev/null 2>&1 || true
  podman volume rm "$own-data" >/dev/null 2>&1 || true
  # The tag the step keeps for a rollback; this run's STATE.txt names it.
  sed -n 's/^pg_image_previous_tag=//p' "$tmp/backup/STATE.txt" 2>/dev/null | xargs -r podman rmi >/dev/null 2>&1 || true
  podman network rm "${own}_default" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
fail() { echo "FAIL: $*"; cat "$tmp/out" 2>/dev/null || true; exit 1; }
podman compose version >/dev/null 2>&1 || fail "podman compose has no provider on this host (install podman-compose)"

mkdir -p "$tmp/$own" "$tmp/backup"
sed -e "s/container_name: vornik-postgres$/container_name: $own/" -e "s/vornik-postgres-data/$own-data/g" \
  "$here/deps.compose.yaml" > "$tmp/$own/deps.compose.yaml"
if grep -vE '^[[:space:]]*#' "$tmp/$own/deps.compose.yaml" | grep 'vornik-postgres' >/dev/null; then fail "the copy still names the installation's container or volume"; fi
podman volume create "$own-data" >/dev/null
podman run -d --name "$own" -e POSTGRES_PASSWORD="$secret" -e POSTGRES_USER=appuser -e POSTGRES_DB=appdb \
  -e PGDATA=/var/lib/postgresql/data/pgdata -v "$own-data:/var/lib/postgresql/data" -p 127.0.0.1::5432 "$old" >/dev/null
port=$(podman port "$own" 5432/tcp)
sql() { podman exec -e PGPASSWORD="$secret" "$own" psql -h 127.0.0.1 -U appuser -d appdb -AtXqc "$1"; }
answers() { # the server accepts the password within a minute
  for _ in $(seq 60); do
    if sql 'SELECT 1' >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  fail "the database does not answer"
}
answers
sql "CREATE TABLE names (n text UNIQUE); INSERT INTO names SELECT 'name-' || g FROM generate_series(1, 1000) g" 2>/dev/null

step() { env -u POSTGRES_PASSWORD -u POSTGRES_USER -u POSTGRES_DB -u POSTGRES_PORT -u POSTGRES_BIND \
  VORNIK_PG_CONTAINER="$own" VORNIK_PG_USER=appuser bash "$here/pg-image-step.sh" "$@" > "$tmp/out" 2>&1; }
sed 's|^\( *PGDATA:\).*|\1 /var/lib/postgresql/data/elsewhere|' "$tmp/$own/deps.compose.yaml" > "$tmp/other.yaml"
mkdir "$tmp/other"; mv "$tmp/other.yaml" "$tmp/other/deps.compose.yaml"
if step --check "$tmp/other"; then fail "a compose file that reads another folder of the volume was accepted"; fi
before=$(podman inspect "$own" --format '{{.Id}}')
step --check "$tmp/$own" || fail "the check refused an install without a .env"
[ "$(podman inspect "$own" --format '{{.Id}}')" = "$before" ] || fail "the check replaced the container"
step "$tmp/$own" "$tmp/backup" || fail "the step failed without a .env"
sed -n 's/^pg_image_previous_tag=//p' "$tmp/backup/STATE.txt" > "$tmp/kept"
grep -qF "$secret" "$tmp/out" && fail "the step printed the password"
[ "$(podman inspect "$own" --format '{{.Id}}')" != "$before" ] || fail "the container was not replaced"
[ "$(sql 'SELECT count(*) FROM names' 2>/dev/null)" = 1000 ] || fail "the rows or the password did not survive"
[ "$(podman port "$own" 5432/tcp)" = "$port" ] || fail "the published address changed from $port"

if podman ps -a --format '{{.Names}}' | grep "^$own-before-" >/dev/null; then fail "the replaced container was left behind"; fi

# The rollback as the step prints it, with the container gone.
cp "$tmp/out" "$tmp/moved"
podman rm -f "$own" >/dev/null
prev=$(cat "$tmp/kept")
# shellcheck disable=SC1091 # written by the step
(. "$tmp/backup/postgres.env" && cd "$tmp/$own" && VORNIK_PG_IMAGE=$prev podman compose -f deps.compose.yaml up -d --no-deps --force-recreate postgres) > "$tmp/out" 2>&1 || fail "the rollback failed"
answers
[ "$(sql 'SELECT count(*) FROM names' 2>/dev/null)" = 1000 ] || fail "the rows are not there after the rollback"
echo "pg-image-step_container_test.sh: PASS"
