#!/usr/bin/env bash
# release-tag-kind.sh <tag> — what kind of tag a release run was started for
# (GitHub #932), for release.yaml's gates; one classifier, so the gates cannot
# disagree. A leading "v" is stripped first.
#   calendar  a release: YYYY.M.N, all three parts numeric
#   suffixed  starts like a calendar version but is not one (2026.12.1-rc1,
#             2026.12, 2026.12.0.1): refused, since no installer stamp can
#             carry it and release candidates are not a release kind
#   other     not a calendar version at all: the gates do not apply
set -euo pipefail
tag="${1:?usage: release-tag-kind.sh <tag>}"
tag="${tag#v}"
if [[ "$tag" =~ ^20[0-9]{2}\.[0-9]+\.[0-9]+$ ]]; then
  echo calendar
elif [[ "$tag" =~ ^20[0-9]{2}\. ]]; then
  echo suffixed
else
  echo other
fi
