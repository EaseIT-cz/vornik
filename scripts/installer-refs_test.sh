#!/usr/bin/env bash
# shellcheck disable=SC2015  # pass/fail never fail, so `A && pass || fail` is an if-then-else here
# Tests for scripts/installer-refs.sh (GitHub #928, enterprise packaging
# design, Amendment 2026-11-27): it prints the two installers' stamped refs,
# podman= then macos=, read the way quickstart-stamp-ref writes them.
#
# Found at: production (the release job refused the 2026.11.8 tag; compared
# as e2e-lane). Regression test at: unit (this script test). Lower because:
# only a tag push reaches the release job; the extraction is the whole of it.
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/installer-refs.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0
pass() { printf 'ok   - %s\n' "$1"; }
fail() { printf 'FAIL - %s\n' "$1"; fails=$((fails + 1)); }

stamp() { # stamp ROOT PODMAN_REF MACOS_REF
	mkdir -p "$1/deployments/podman" "$1/deployments/macos"
	# shellcheck disable=SC2016  # the ${...} is literal installer text
	printf '#!/bin/bash\nDEFAULT_VORNIK_REF="%s"\nREF="${VORNIK_REF:-$DEFAULT_VORNIK_REF}"\n' "$2" >"$1/deployments/podman/quickstart.sh"
	# shellcheck disable=SC2016  # the ${...} is literal installer text
	printf '#!/bin/bash\nREF="${VORNIK_REF:-%s}"\n' "$3" >"$1/deployments/macos/install.sh"
}

stamp "$tmp/a" 2026.12.1 2026.12.1
out="$(bash "$script" "$tmp/a")"; rc=$?
[ "$rc" -eq 0 ] && [ "$out" = "$(printf 'podman=2026.12.1\nmacos=2026.12.1')" ] && pass "both refs read, podman first" || fail "both refs: rc=$rc out=$out"

stamp "$tmp/b" 2026.11.8 2026.11.7
out="$(bash "$script" "$tmp/b")"
[ "$(sed -n 's/^podman=//p' <<<"$out")" = 2026.11.8 ] && [ "$(sed -n 's/^macos=//p' <<<"$out")" = 2026.11.7 ] && pass "each installer keeps its own ref" || fail "distinct refs: $out"

# The podman script also carries REF="${VORNIK_REF:-$DEFAULT_VORNIK_REF}";
# that line must not be read as the podman ref, and the first match wins.
printf 'DEFAULT_VORNIK_REF="2026.1.1"\n' >>"$tmp/a/deployments/podman/quickstart.sh"
out="$(bash "$script" "$tmp/a")"
[ "$(sed -n 's/^podman=//p' <<<"$out")" = 2026.12.1 ] && pass "the first match wins, as the release gate's head -1" || fail "first match: $out"

mkdir -p "$tmp/c"
out="$(bash "$script" "$tmp/c" 2>&1)"; rc=$?
[ "$rc" -ne 0 ] && pass "a missing installer is an error, not an empty ref" || fail "missing installer must fail: rc=$rc out=$out"

[ "$fails" -eq 0 ] || { echo "installer-refs_test: $fails failure(s)"; exit 1; }
echo "installer-refs_test: all passed"
