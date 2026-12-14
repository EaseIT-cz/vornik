#!/usr/bin/env bash
#
# release-audit.sh — for the last N EE releases, did the publication actually
# produce the artifacts the release promised?
#
# Gaps 5 and 6 of enterprise-packaging-design.md's 2026-09-22 amendment. Both
# are OUTCOMES that the 2026-09-06 and 2026-09-22 work mechanised the TRIGGER
# for and left unverified:
#
#   Gap 5 — a CE tag fires publish-agent-image, but nothing asserts the image
#           :<tag> ever reached the registry. A build failure, a registry push
#           failure or an exhausted quota leaves no versioned image and the
#           release is still declared complete.
#   (Gap 6, the EE mirror's sync PR, is retired with the mirror: EaseIT-cz
#   migration design §6.)
#   Gap 7 — from 2026.12.3 (GitHub #1099), the release carries the agent
#           image's signed digests (vornik-agent-digests.txt and .asc), and the
#           tag still names them: a CE re-run that pushed the tag again after
#           signing is reported, naming the platform.
#
# It also checks the CE publish token's recorded expiry (migration plan T6.6).
#
# Usage: scripts/release-audit.sh [count]
#        scripts/release-audit.sh --check-token   (the token expiry only)
#        scripts/release-audit.sh --ce-prs        (community PRs waiting on us)
#        scripts/release-audit.sh --agent-digests <tag> <file>
#                                   (Gap 7's comparison alone, for its test)
set -uo pipefail

EE="${RELEASE_AUDIT_EE_REPO:-EaseIT-cz/vornik}"
CE="${RELEASE_AUDIT_CE_REPO:-EaseIT-cz/vornik}"
IMAGE="${RELEASE_AUDIT_IMAGE:-ghcr.io/easeit-cz/vornik-agent}"

problems=0
# The `return 0` is not decoration. Without it the function's status is the
# `[ -n ... ]` test, which is FALSE whenever GITHUB_STEP_SUMMARY is unset — so
# the last note in the success path made the whole script exit 1 while printing
# "All audited releases produced what they promised". A control that reports
# success and exits failure is the tenet-4 failure in its purest form, and this
# one was in the script written to catch that class.
note() {
	printf '%s\n' "$1"
	[ -n "${GITHUB_STEP_SUMMARY:-}" ] && printf '%s\n' "$1" >> "$GITHUB_STEP_SUMMARY"
	return 0
}
bad()  { note "- **$1**"; problems=$((problems + 1)); }

# The CE publish token (CE_PUBLISH_TOKEN, a fine-grained PAT) expires, and
# GitHub does not expose the expiry to Actions; RELEASE.md's rotation step
# records it in the CE_PUBLISH_TOKEN_EXPIRES repository variable. Nothing binds
# the variable to the token, so a missing, empty or unparseable value FAILS:
# a silent pass would hide exactly the rotation-without-update this exists
# for. 30 days or fewer fails too: this audit is weekly and not on the release
# path, so failing is a month's alarm, never a blocked release.
check_token() {
	local expires="${CE_PUBLISH_TOKEN_EXPIRES:-}" today="${RELEASE_AUDIT_TODAY:-$(date -u +%F)}" days
	if [ -z "$expires" ]; then
		bad "CE_PUBLISH_TOKEN_EXPIRES is not set — record the publish token's expiry (YYYY-MM-DD) as a repository variable when it is created or rotated"
		return
	fi
	local exp_s now_s
	if ! [[ "$expires" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] || ! exp_s=$(date -u -d "$expires" +%s 2>/dev/null); then
		bad "CE_PUBLISH_TOKEN_EXPIRES='$expires' is not a date (YYYY-MM-DD)"
		return
	fi
	now_s=$(date -u -d "$today" +%s)
	days=$(( (exp_s - now_s) / 86400 ))
	if [ "$days" -le 30 ]; then
		bad "the CE publish token expires on $expires ($days day(s) left) — rotate it and update CE_PUBLISH_TOKEN_EXPIRES (RELEASE.md)"
	else
		note "- CE publish token expires on $expires ($days days left)"
	fi
}

# --ce-prs (GitHub #840, export runbook amendment 2026-11-19): the open
# community PRs older than 7 days that no maintainer (an OWNER, MEMBER or
# COLLABORATOR) has commented on or reviewed, and open PRs a CE sync already
# shipped (CE-PR-Shipped on public main), which the export failed to close.
# It reports; it fails nothing (2026-11-19: #19 had waited 42 days unseen).
check_ce_prs() {
	local today now_s rows n created age answered shipped=0 waiting=0 examined=0
	today="${RELEASE_AUDIT_TODAY:-$(date -u +%F)}"
	now_s=$(date -u -d "$today" +%s)
	rows="$(gh pr list -R "$CE" --state open --limit 200 --json number,createdAt --jq '.[] | "\(.number)\t\(.createdAt)"' 2>/dev/null)" || {
		note "- could not list the open pull requests on $CE"; return 0; }
	local shipped_list
	shipped_list="$(gh api "repos/$CE/commits?sha=main&per_page=100" --jq '.[].commit.message' 2>/dev/null |
		sed -n "s#^CE-PR-Shipped: $CE\#\([0-9][0-9]*\)\$#\1#p" | sort -u)"
	note "## Community pull requests on $CE"
	while IFS=$'\t' read -r n created; do
		[ -n "$n" ] || continue
		examined=$((examined + 1))
		if grep -qx "$n" <<<"$shipped_list"; then
			note "- #$n was shipped by a CE sync but is still open: close it with a link to the sync commit"
			shipped=$((shipped + 1))
			continue
		fi
		age=$(( (now_s - $(date -u -d "${created%%T*}" +%s)) / 86400 ))
		[ "$age" -gt 7 ] || continue
		answered="$( { gh api "repos/$CE/issues/$n/comments" --jq '.[].author_association' 2>/dev/null
			gh api "repos/$CE/pulls/$n/reviews" --jq '.[].author_association' 2>/dev/null; } | grep -cE '^(OWNER|MEMBER|COLLABORATOR)$')"
		if [ "${answered:-0}" = 0 ]; then
			note "- #$n has waited $age days with no maintainer response"
			waiting=$((waiting + 1))
		fi
	done <<<"$rows"
	note "- examined $examined open pull request(s): $waiting waiting on a maintainer over 7 days, $shipped shipped but open"
}

# Gap 7 (GitHub #1099): the first release that carries the signed agent
# digests; older releases are not audited for them.
AGENT_DIGESTS_SINCE=2026.12.3
version_ge() { [ "$(printf '%s\n%s\n' "$2" "$1" | sort -V | sed -n 1p)" = "$2" ]; }

# check_agent_digests <tag> <file>: the signed lines must equal what the
# registry reports for the tag now (the shared read-back, never a local store).
check_agent_digests() {
	local tag="$1" file="$2" now
	if ! now="$(bash "$(dirname "$0")/release-image-digests.sh" "$IMAGE:$tag" "$tag" vornik-agent 2>&1)"; then
		bad "could not read \`$IMAGE:$tag\` back to compare with its signed digests: $now"
		return 0
	fi
	if [ "$now" = "$(cat "$file")" ]; then
		note "- signed agent digests for \`$tag\` match the registry"
		return 0
	fi
	local moved
	moved="$(diff <(printf '%s\n' "$now") "$file" | sed -n 's/^< [0-9a-f]*  //p' | tr '\n' ' ')"
	bad "the agent image tag \`$IMAGE:$tag\` moved after its digests were signed (now differs for: $moved) — a CE re-run pushed it again; consumers pull the signed digests"
}

# agent_digests_job_running <tag>: the release workflow for the tag is still
# queued or running (its agent-digests job waits up to 90 minutes for the CE
# image, so a missing file then is expected, not a defect).
agent_digests_job_running() {
	gh run list -R "$EE" --workflow release.yaml -L 20 --json status,headBranch 2>/dev/null | \
		python3 -c '
import json, sys
tag = sys.argv[1]
try:
    runs = json.load(sys.stdin)
except Exception:
    sys.exit(1)
sys.exit(0 if any(r.get("headBranch") == tag and r.get("status") in ("queued", "in_progress", "waiting", "requested") for r in runs) else 1)' "$1"
}

if [ "${1:-}" = "--agent-digests" ]; then
	[ "$#" -eq 3 ] || { echo "usage: release-audit.sh --agent-digests <tag> <file>" >&2; exit 2; }
	check_agent_digests "$2" "$3"
	[ "$problems" -eq 0 ] || exit 1
	exit 0
fi

if [ "${1:-}" = "--ce-prs" ]; then
	check_ce_prs
	exit 0
fi

if [ "${1:-}" = "--check-token" ]; then
	check_token
	[ "$problems" -eq 0 ] || exit 1
	exit 0
fi
COUNT="${1:-5}"

tags=$(gh release list -R "$EE" -L "$COUNT" 2>/dev/null | cut -f1)
[ -n "$tags" ] || { echo "release-audit: no releases found on $EE"; exit 1; }

note "## Release audit — last $COUNT releases of $EE"
check_token

for tag in $tags; do
	note ""
	note "### $tag"

	# --- Gap 5: the versioned agent image ---------------------------------
	#
	# ANONYMOUS. ghcr.io/easeit-cz/vornik-agent is public, so reading its
	# manifest needs no token and no new secret — the same reasoning
	# wait-ce-ci.sh already uses for the public CE run.
	#
	# A MISS IS NOT IMMEDIATELY A FAILURE. GHCR is eventually consistent and
	# a freshly pushed manifest can be unresolvable for tens of seconds. But
	# EXHAUSTING the attempts IS a failure — a "poll until it resolves" with
	# no terminal state turns a missing image into a slow green, which is the
	# whole defect class this audit exists for.
	found=0
	for attempt in 1 2 3; do
		if token=$(curl -fsS "https://ghcr.io/token?scope=repository:${IMAGE#ghcr.io/}:pull&service=ghcr.io" 2>/dev/null | \
		           python3 -c 'import json,sys;print(json.load(sys.stdin).get("token",""))' 2>/dev/null) && [ -n "$token" ]; then
			if curl -fsS -o /dev/null -H "Authorization: Bearer $token" \
			   -H 'Accept: application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json' \
			   "https://ghcr.io/v2/${IMAGE#ghcr.io/}/manifests/$tag" 2>/dev/null; then
				found=1; break
			fi
		fi
		[ "$attempt" -lt 3 ] && sleep 10
	done
	if [ "$found" -eq 1 ]; then
		note "- agent image \`$IMAGE:$tag\` resolves"
	else
		# MISSING vs STILL BUILDING. The image build takes ~18 minutes and this
		# retry loop waits 30 seconds, so an audit run shortly after a release
		# would report a red for an image that is on its way. A control that
		# cannot tell "absent" from "not finished yet" reports the first and
		# means the second — the same tenet-4 shape this audit exists to catch,
		# so it asks the build instead of guessing from the registry alone.
		#
		# PENDING is not a pass: it is reported and does NOT count as a
		# problem, because there is nothing for an operator to do yet. A build
		# that has FAILED or that never started is a problem, and says which.
		build=$(gh run list -R "${CE_REPO_FOR_IMAGE:-$CE}" \
			--workflow publish-agent-image.yml -L 20 \
			--json status,conclusion,headBranch 2>/dev/null | \
			python3 -c "
import json,sys
tag=sys.argv[1]
try:
    for r in json.load(sys.stdin):
        if r.get('headBranch')==tag:
            print(r['status'], r.get('conclusion') or ''); break
    else: print('none')
except Exception: print('unknown')" "$tag" 2>/dev/null)
		case "$build" in
			in_progress*|queued*|requested*|waiting*)
				note "- agent image \`$IMAGE:$tag\` PENDING — publish-agent-image is still running for this tag" ;;
			completed*success*)
				bad "NO agent image \`$IMAGE:$tag\` although publish-agent-image SUCCEEDED for this tag — the build reported success and the registry has nothing" ;;
			none*)
				bad "NO agent image \`$IMAGE:$tag\` and publish-agent-image never ran for it — the CE tag should fire it; check the tag exists on the CE repo" ;;
			*)
				bad "NO agent image \`$IMAGE:$tag\` — publish-agent-image for this tag is \`$build\`" ;;
		esac
	fi

	# --- Gap 7: the signed agent digests (GitHub #1099) ------------------
	if version_ge "${tag#v}" "$AGENT_DIGESTS_SINCE"; then
		dl="$(mktemp -d)"
		if gh release download "$tag" -R "$EE" -p vornik-agent-digests.txt -p vornik-agent-digests.txt.asc -D "$dl" >/dev/null 2>&1 \
			&& [ -s "$dl/vornik-agent-digests.txt" ] && [ -s "$dl/vornik-agent-digests.txt.asc" ]; then
			check_agent_digests "${tag#v}" "$dl/vornik-agent-digests.txt"
		elif [ "$found" -eq 0 ]; then
			note "- signed agent digests for \`$tag\` PENDING — the agent image is not in the registry yet"
		elif agent_digests_job_running "$tag"; then
			note "- signed agent digests for \`$tag\` PENDING — the release's agent-digests job is still running"
		else
			bad "NO signed agent digests on \`$tag\` although the agent image exists — sign them: gh workflow run release.yaml --ref $tag -f agent_digests=true"
		fi
		rm -rf "$dl"
	fi

	# --- the CE release object -------------------------------------------
	if gh release view "$tag" -R "$CE" >/dev/null 2>&1; then
		note "- $CE has a release for \`$tag\`"
	else
		bad "$CE has a TAG but no RELEASE for \`$tag\`"
	fi

done

note ""
if [ "$problems" -gt 0 ]; then
	note "**$problems problem(s).** Each names its resolution above."
	exit 1
fi
note "**All audited releases produced what they promised.**"
exit 0
