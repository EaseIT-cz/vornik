#!/usr/bin/env bash
# shellcheck disable=SC2015,SC2034 # ok/bad return 0; VORNIK_BENCH_BINARY is read by the evaluated line
# Tests for the reproduce script's default bench daemon binary (GitHub #1004
# finding 2): the default is an edition-neutral name a Community user can
# have, and VORNIK_BENCH_BINARY still wins.
#
# Run: bash scripts/agentbench-binary-default_test.sh
set -u
SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/agentbench-reproduce.sh"
pass=0
fail=0
ok() { echo "PASS: $1"; pass=$((pass + 1)); }
bad() { echo "FAIL: $1"; fail=$((fail + 1)); }

line=$(grep -E '^DAEMON_BINARY="\$\{VORNIK_BENCH_BINARY:-.*\}"$' "$SCRIPT") || { echo "FAIL: no one-line DAEMON_BINARY default in the script"; exit 1; }
HOME=/home/u
unset VORNIK_BENCH_BINARY
eval "$line"
[ "$DAEMON_BINARY" = "/home/u/.local/bin/vornik-bench" ] && ok "the default is ~/.local/bin/vornik-bench" || bad "default is $DAEMON_BINARY"
case "$DAEMON_BINARY" in *enterprise*) bad "the default names an edition" ;; *) ok "the default names no edition" ;; esac
VORNIK_BENCH_BINARY=/opt/x/vornik
eval "$line"
[ "$DAEMON_BINARY" = "/opt/x/vornik" ] && ok "VORNIK_BENCH_BINARY wins" || bad "got $DAEMON_BINARY"

echo "agentbench-binary-default: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
