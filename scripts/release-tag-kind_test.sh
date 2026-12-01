#!/usr/bin/env bash
# release-tag-kind_test.sh — the one classifier of a release tag (#932):
# calendar (a release), suffixed (refused: no stamp can match it), other
# (skipped). Run: bash scripts/release-tag-kind_test.sh
set -u
here="$(cd "$(dirname "$0")" && pwd)"
fail=0
check() {
  got="$(bash "$here/release-tag-kind.sh" "$1" 2>/dev/null)" || true
  if [ "$got" = "$2" ]; then echo "ok   - $1 is $2"; else echo "FAIL - $1: got '$got', want $2"; fail=1; fi
}
check 2026.12.0 calendar
check v2026.12.0 calendar
check 2026.9.10 calendar
check 2026.12.1-rc1 suffixed
check v2026.12.1-rc1 suffixed
check 2026.12 suffixed
check 2026.12.0.1 suffixed
check ent-v1.2.3 other
check latest other
check v1.2.3 other
exit "$fail"
