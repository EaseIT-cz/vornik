#!/usr/bin/env bash
# issue-clock_test.sh — the clock records start, switch and stop per session,
# turns a repeat start into a switch, and posts "Work started" once (#1179).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail=0; check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }

# A fake gh: records calls; answers comments from $tmp/comments.json.
mkdir -p "$tmp/bin"
cat > "$tmp/bin/gh" <<'GH'
#!/usr/bin/env bash
echo "$*" >> "$FAKE_GH_LOG"
if [ "$1" = api ]; then cat "$FAKE_GH_COMMENTS" 2>/dev/null | python3 -c 'import json,sys; [print(c["body"]) for c in json.load(sys.stdin)]' ; fi
GH
chmod +x "$tmp/bin/gh"
export GH="$tmp/bin/gh" FAKE_GH_LOG="$tmp/gh.log" FAKE_GH_COMMENTS="$tmp/comments.json"
export ISSUE_CLOCK_LEDGER="$tmp/ledger.tsv" ISSUE_CLOCK_REPO=o/r
echo '[]' > "$tmp/comments.json"
clock() { ISSUE_CLOCK_NOW=$1 CLAUDE_CODE_SESSION_ID=$2 "$here/issue-clock.sh" "${@:3}" >/dev/null; }

clock 2026-12-19T10:00:00Z s1 start 7
check "a first start is a start" "grep -qP '^2026-12-19T10:00:00Z\ts1\tstart\t7$' $tmp/ledger.tsv"
check "a first start posts Work started" "grep -q 'issue comment 7 -R o/r --body Work started 2026-12-19T10:00:00Z' $tmp/gh.log"
clock 2026-12-19T10:30:00Z s2 start 7
check "a second start, in another session, is a switch" "grep -qP '^2026-12-19T10:30:00Z\ts2\tswitch\t7$' $tmp/ledger.tsv"
check "Work started is posted once" "[ \$(grep -c 'issue comment' $tmp/gh.log) = 1 ]"
echo '[{"body":"Work started 2026-12-01T09:00:00Z"}]' > "$tmp/comments.json"
clock 2026-12-19T11:00:00Z s1 start 8
check "a start the issue's comments already record is a switch" "grep -qP '\ts1\tswitch\t8$' $tmp/ledger.tsv"
clock 2026-12-19T11:30:00Z s1 stop
check "stop has no issue" "grep -qP '^2026-12-19T11:30:00Z\ts1\tstop\t$' $tmp/ledger.tsv"
out=$(CLAUDE_CODE_SESSION_ID=s1 "$here/issue-clock.sh" show); export out
check "show names no active issue after a stop" "grep -q 'active: none' <<<\"\$out\""
if CLAUDE_CODE_SESSION_ID='' "$here/issue-clock.sh" start 9 2>/dev/null; then r=0; else r=$?; fi
check "no session id records nothing" "[ $r = 1 ] && ! grep -qP '\t9$' $tmp/ledger.tsv"
if CLAUDE_CODE_SESSION_ID=s1 "$here/issue-clock.sh" start abc 2>/dev/null; then r=0; else r=$?; fi
check "a non-numeric issue is refused" "[ $r = 2 ]"
exit $fail
