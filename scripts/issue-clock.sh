#!/usr/bin/env bash
# issue-clock.sh — record which issue this Claude Code session works on
# (GitHub #1179; https://docs.vornik.io §3).
#
#   issue-clock.sh start N    begin work on issue N (posts "Work started <UTC>"
#                             on the issue the first time; a repeat start is
#                             recorded as a switch)
#   issue-clock.sh switch N   this session now works on issue N
#   issue-clock.sh stop       this session works on no issue
#   issue-clock.sh show       this session's current issue and its last lines
#
# The ledger is $(git rev-parse --git-common-dir)/vornik-issue-clock.tsv,
# shared by every worktree of the clone and never committed. A line is
# <UTC>\t<session id>\t<event>\t<issue>. The session id is
# CLAUDE_CODE_SESSION_ID; without it nothing is recorded.
#
# Test seams: ISSUE_CLOCK_LEDGER (ledger path), ISSUE_CLOCK_NOW (timestamp),
# ISSUE_CLOCK_REPO (owner/name), GH (the gh binary).
set -euo pipefail

cmd=${1:-}
n=${2:-}
gh=${GH:-gh}
repo=${ISSUE_CLOCK_REPO:-EaseIT-cz/vornik}
ledger=${ISSUE_CLOCK_LEDGER:-$(git rev-parse --git-common-dir)/vornik-issue-clock.tsv}
now=${ISSUE_CLOCK_NOW:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
session=${CLAUDE_CODE_SESSION_ID:-}

usage() { sed -n '4,10p' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
need_issue() { [[ "$n" =~ ^[0-9]+$ ]] || { echo "issue-clock: $cmd needs an issue number" >&2; exit 2; }; }
need_session() { [ -n "$session" ] || { echo "issue-clock: CLAUDE_CODE_SESSION_ID is not set; nothing recorded" >&2; exit 1; }; }
record() { printf '%s\t%s\t%s\t%s\n' "$now" "$session" "$1" "$2" >> "$ledger"; echo "issue-clock: $1 ${2:+#$2} at $now"; }

# started_before reports whether issue N has a start in the ledger (any
# session) or a "Work started" comment on the issue.
started_before() {
	if [ -f "$ledger" ] && awk -F'\t' -v n="$n" '$3=="start" && $4==n {f=1} END{exit !f}' "$ledger"; then
		return 0
	fi
	local bodies
	bodies=$("$gh" api "repos/$repo/issues/$n/comments" --paginate --jq '.[].body' 2>/dev/null || true)
	grep -q '^Work started ' <<<"$bodies"
}

case "$cmd" in
start)
	need_issue; need_session
	if started_before; then
		record switch "$n"
	else
		record start "$n"
		"$gh" issue comment "$n" -R "$repo" --body "Work started $now" >/dev/null
	fi
	;;
switch) need_issue; need_session; record switch "$n" ;;
stop) need_session; record stop "" ;;
show)
	need_session
	[ -f "$ledger" ] || { echo "issue-clock: no ledger yet"; exit 0; }
	awk -F'\t' -v s="$session" '$2==s' "$ledger" | tail -5
	awk -F'\t' -v s="$session" '$2==s {e=$3; i=$4} END{ if (e=="start"||e=="switch") print "active: #" i; else print "active: none" }' "$ledger"
	;;
*) usage ;;
esac
