#!/usr/bin/env bash
# vornik_auth_hint_test.sh — the slash commands' advice for a rejected key
# (GitHub #1198; field report 2026-12-21: /upload printed a bare "HTTP 401"
# and the agent offered to paste a 20 KB file through the conversation).
# Found at: production. Lower because: the commands print this helper's text
# on a 401; the helper decides it.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
fail() { echo "FAIL: $*" >&2; exit 1; }
hint() { VORNIK_URL="$1" VORNIK_COMPANION_TOKEN="sk-vornik-secret" python3 -c "import sys; sys.path.insert(0, '$here'); import vornik_auth_hint; print(vornik_auth_hint.rejected($2))"; }

out=$(hint "https://vornik.example/" 401)
for want in "rejected this session's companion key (HTTP 401)" "vornikctl companion login" "https://vornik.example/ui/companion" "shell profile" "Do not paste file content"; do
  grep -qF "$want" <<<"$out" || fail "the 401 advice lacks: $want"
done
grep -q "sk-vornik-secret" <<<"$out" && fail "the advice printed the key"
grep -qF "(HTTP 403)" <<<"$(hint "https://vornik.example" 403)" || fail "403 is not treated as a rejected key"
[ -z "$(hint "https://vornik.example" 500)" ] || fail "a 500 got the rejected-key advice"
echo "PASS: vornik_auth_hint names the fix for a rejected key, and only for 401 and 403"
