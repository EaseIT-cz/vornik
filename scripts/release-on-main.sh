#!/usr/bin/env bash
# release-on-main.sh SHA — may this commit be released? Only when it is on main
# (GitHub #1781, enterprise packaging design, amendment 2026-12-31).
#
# Asked by release-preflight.sh for the tag's commit, and by release.yaml's
# agent-digests job for the commit whose scripts are about to get the signing
# key. GitHub is asked, not the clone: that job's checkout holds one commit.
#
# It stops a tag or a dispatch put on a branch by mistake. It is no boundary
# against a person who can push: a branch's own workflow file can leave it out.
set -euo pipefail
# shellcheck source=scripts/ci-full-run.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-full-run.sh"

sha="${1:?usage: release-on-main.sh SHA}"
[[ "$sha" =~ ^[0-9a-f]{40}$ ]] || { echo "::error::not a full commit id: $sha"; exit 1; }
answer="$RUNNER_TEMP/release-on-main"
if gh_api_retry "$answer" "repos/$GITHUB_REPOSITORY/compare/main...$sha" --jq .status; then
  status="$(cat "$answer")"
elif [ "$GH_API_LAST_STATUS" = 404 ]; then
  status="no history shared with main"
else
  status=""
fi
case "$status" in ""|null)
  echo "::error::Cannot ask GitHub whether $sha is on main; nothing is released. Re-run."
  exit 1 ;;
esac
case "$status" in
  identical|behind) echo "on main: $sha" ;;
  *) echo "::error::$sha is not on main ($status). A release comes from main: merge the commit, run the full CI on main, and tag that commit."
     exit 1 ;;
esac
