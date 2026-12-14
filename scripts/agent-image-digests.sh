#!/usr/bin/env bash
# agent-image-digests.sh <tag>
#
# Prints the signed agent-image digests file's lines for a release (GitHub
# #1099, enterprise packaging design, amendment 2026-12-13, P5). The CE
# repository's publish-agent-image workflow builds ghcr.io/easeit-cz/vornik-agent
# for linux/amd64 and linux/arm64 when the CE tag lands, which the release
# dispatches after it has published. So this waits for the tag's complete
# manifest list (polling every AGENT_DIGESTS_POLL_SECONDS, default 60, for at
# most AGENT_DIGESTS_DEADLINE_SECONDS, default 5400 = 90 minutes, from its own
# start), then prints release-image-digests.sh's lines. On timeout it prints
# nothing and fails, naming the tag; a later workflow_dispatch of the release
# workflow with agent_digests signs it once the image exists. The image is
# public, so the read needs no login.
set -euo pipefail

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
  echo "usage: agent-image-digests.sh <tag>" >&2
  exit 2
fi
tag=$1
ref="ghcr.io/easeit-cz/vornik-agent:$tag"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
poll="${AGENT_DIGESTS_POLL_SECONDS:-60}"
deadline="${AGENT_DIGESTS_DEADLINE_SECONDS:-5400}"
start=$(date +%s)

while :; do
  # A tag that does not exist yet, or a list still missing a platform, fails
  # the read-back; wait and read again.
  if out="$(bash "$here/release-image-digests.sh" "$ref" "$tag" vornik-agent 2>"${TMPDIR:-/tmp}/agent-digests.$$.err")"; then
    rm -f "${TMPDIR:-/tmp}/agent-digests.$$.err"
    printf '%s\n' "$out"
    exit 0
  fi
  if [ $(( $(date +%s) - start )) -ge "$deadline" ]; then
    echo "agent-image-digests: $ref was not complete within ${deadline}s; nothing signed. Last read: $(tail -n 1 "${TMPDIR:-/tmp}/agent-digests.$$.err" 2>/dev/null)" >&2
    rm -f "${TMPDIR:-/tmp}/agent-digests.$$.err"
    exit 1
  fi
  sleep "$poll"
done
