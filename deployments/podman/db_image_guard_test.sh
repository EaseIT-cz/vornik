#!/usr/bin/env bash
# db_image_guard_test.sh — the quickstart never moves an existing database to
# a new image (GitHub #1194; postgres image pin design §2.3). Sources only
# quickstart.sh's functions (guarded main) and stubs podman on PATH.
# Found at: production (2026-12-20, a database recreated on a newer glibc
# needed a collation rebuild by hand, #1101). Lower because: the guard's
# decision is what a re-run quickstart would have got wrong; the stub drives
# each case without a container.
set -u
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=/dev/null # only two functions of quickstart.sh are used
VORNIK_QUICKSTART_SOURCED=1 . "$here/quickstart.sh"

tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/compose"
cat > "$tmp/compose/deps.compose.yaml" <<'EOF'
services:
  postgres:
    image: ${VORNIK_PG_IMAGE:-docker.io/pgvector/pgvector@sha256:new}
EOF
# podman stub: STUB_VOLUMES lists volumes; STUB_PINNED is the pin's local ID
# (empty = not pulled); STUB_CONTAINER is the container's image (empty = none).
cat > "$tmp/bin/podman" <<'EOF'
#!/bin/sh
case "$1 $2" in
  "volume ls") printf '%s\n' $STUB_VOLUMES ;;
  "image inspect") [ -n "$STUB_PINNED" ] && echo "$STUB_PINNED" || exit 1 ;;
  "inspect vornik-postgres") [ -n "$STUB_CONTAINER" ] && echo "$STUB_CONTAINER" || exit 1 ;;
esac
EOF
chmod +x "$tmp/bin/podman"

fail=0
expect() { # expect <ok|refuse> <name> VAR=value ...
	want=$1 name=$2; shift 2
	# shellcheck disable=SC2016 # the script runs in the child bash, with its own $0 and $1
	if env PATH="$tmp/bin:/usr/bin:/bin" "$@" bash -c '. "$0"; db_image_guard "$1"' "$tmp/lib.sh" "$tmp/compose"; then got=ok; else got=refuse; fi
	if [ "$got" = "$want" ]; then echo "ok   $name"; else echo "FAIL $name (got $got)"; fail=1; fi
}

# A tiny library file with just the two functions, so the subshell above can
# load them without the rest of quickstart.sh.
{ declare -f db_volume_absent; declare -f db_image_guard; } > "$tmp/lib.sh"

expect ok     "fresh install (no volume) proceeds"              STUB_VOLUMES="" STUB_PINNED="" STUB_CONTAINER=""
expect ok     "existing database already on the pin proceeds"   STUB_VOLUMES="vornik-postgres-data" STUB_PINNED="sha-new" STUB_CONTAINER="sha-new"
expect refuse "existing database on another image refuses"      STUB_VOLUMES="vornik-postgres-data" STUB_PINNED="sha-new" STUB_CONTAINER="sha-old"
expect refuse "existing volume, pin not pulled, refuses"        STUB_VOLUMES="vornik-postgres-data" STUB_PINNED="" STUB_CONTAINER="sha-old"
expect refuse "existing volume, no container, refuses"          STUB_VOLUMES="vornik-postgres-data" STUB_PINNED="sha-new" STUB_CONTAINER=""
expect ok     "VORNIK_DB_IMAGE_OK=1 overrides"                  STUB_VOLUMES="vornik-postgres-data" STUB_PINNED="sha-new" STUB_CONTAINER="sha-old" VORNIK_DB_IMAGE_OK=1
exit $fail
