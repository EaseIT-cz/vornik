#!/usr/bin/env bash
# agent-digests-tag.sh
#
# Prints the release tag the agent-digests job signs (GitHub #1116, enterprise
# packaging design, amendment 2026-12-14): AGENT_TAG when set (a dispatch from
# main names the release), else GITHUB_REF_NAME without a leading "v" (a tag
# push, or a dispatch on the tag). Refuses anything that is not YYYY.MM.N, so
# a dispatch input never reaches a script, GITHUB_ENV or `gh` unchecked.
set -euo pipefail

tag="${AGENT_TAG:-}"
if [ -z "$tag" ]; then
  tag="${GITHUB_REF_NAME:-}"
  tag="${tag#v}"
fi
if ! [[ "$tag" =~ ^20[0-9]{2}\.[0-9]{1,2}\.[0-9]+$ ]]; then
  echo "agent-digests-tag: not a release tag (want YYYY.MM.N): '$tag'" >&2
  exit 1
fi
printf '%s\n' "$tag"
