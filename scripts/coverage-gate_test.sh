#!/usr/bin/env bash
# coverage-gate_test.sh: a security package under its own floor fails the gate
# although the product as a whole passes (GitHub #1671).
#
# Found at: review (2026-12-29: internal/netguard at 56% under a green gate).
# Design: https://docs.vornik.io, Amendment
# 2026-12-29.
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(dirname "$here")"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0

# `go tool cover -func` reads the source, so the profile names real files:
# netguard 6 of 10 statements, safepath 90 of 90, a test helper 0 of 900.
module="$(awk '/^module /{print $2}' "$root/go.mod")"
src() { (cd "$root" && find "internal/$1" -maxdepth 1 -name '*.go' ! -name '*_test.go' | sort | awk 'NR == 1'); }
{
	echo 'mode: atomic'
	echo "$module/$(src netguard):1.1,2.1 6 1"
	echo "$module/$(src netguard):3.1,4.1 4 0"
	echo "$module/$(src safepath):1.1,2.1 90 7"
	echo "$module/$(src persistence/repotest):1.1,2.1 900 0"
} >"$tmp/profile"

# check <what> <exit status> <text in the output> <floors> [threshold]
check() {
	local out rc
	out="$(cd "$root" && COVERAGE_FLOORS="$4" bash "$here/coverage-gate.sh" "$tmp/profile" "${5:-0}" 2>&1)"
	rc=$?
	if [ "$rc" = "$2" ] && grep -qF -- "$3" <<<"$out"; then
		echo "ok   - $1"
	else
		echo "FAIL - $1: exit $rc, want $2 and \"$3\" in:" >&2
		echo "$out" >&2
		fails=$((fails + 1))
	fi
}

check "a package on its floor passes" 0 "2 packages have a floor of their own" $'internal/netguard 60\ninternal/safepath 100'
check "a package below its floor fails" 1 "internal/netguard: 60.0% is below its floor of 61%" $'internal/netguard 61\ninternal/safepath 100'
check "a package nobody measured fails" 1 "internal/gone is not in the profile" 'internal/gone 1'
check "a name that only ends alike is another package" 1 "internal/guard is not in the profile" 'internal/guard 1'
check "a line that is no floor fails" 1 "bad floor: internal/netguard" 'internal/netguard'
check "an empty list of floors fails" 1 "no floors: the list is empty" ''
check "the total still fails by itself" 1 "is below the 101% floor" 'internal/netguard 60' 101

# The real list: every package exists, and none has two floors.
list="$(awk '/^FLOORS=/{on=1;next} /^}"/{on=0} on{print $1}' "$here/coverage-gate.sh")"
[ "$(wc -l <<<"$list")" -ge 20 ] || { echo "FAIL - the list of floors was not read: $list" >&2; fails=$((fails + 1)); }
while read -r pkg; do
	[ -d "$root/$pkg" ] || { echo "FAIL - $pkg has a floor and does not exist" >&2; fails=$((fails + 1)); }
done <<<"$list"
[ -z "$(sort <<<"$list" | uniq -d)" ] || { echo "FAIL - a package has two floors" >&2; fails=$((fails + 1)); }

[ "$fails" = 0 ] || { echo "coverage-gate_test: $fails failed" >&2; exit 1; }
echo "coverage-gate_test: all pass"
