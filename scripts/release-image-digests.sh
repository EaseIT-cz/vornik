#!/usr/bin/env bash
# release-image-digests.sh <image-ref> <tag> <name>
#
# Reads a released image's manifest list back FROM THE REGISTRY (skopeo
# inspect --raw docker://<image-ref>), never from a local store, and prints
# the lines of a signed digests file:
#
#   <sha256 hex>  <name>@<tag>                 the manifest list
#   <sha256 hex>  <name>@<tag>/linux-<arch>    one per platform (amd64, arm64)
#
# A list missing a platform fails and prints nothing, so nothing wrong is
# signed. Shared by the scraper (publish-scraper-image.sh, GitHub #788) and
# the agent image (agent-image-digests.sh, GitHub #1099): one read-back
# (enterprise packaging design, amendment 2026-12-13, P5).
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "usage: release-image-digests.sh <image-ref> <tag> <name>" >&2
  exit 2
fi
ref=$1 tag=$2 name=$3
platforms=(amd64 arm64)

raw="$(skopeo inspect --raw "docker://$ref")"
list_hex="$(printf '%s' "$raw" | sha256sum | cut -d' ' -f1)"

lines=("$list_hex  $name@$tag")
for arch in "${platforms[@]}"; do
  hex="$(printf '%s' "$raw" | python3 -c '
import json, sys
arch = sys.argv[1]
for m in json.load(sys.stdin).get("manifests", []):
    p = m.get("platform", {})
    if p.get("os") == "linux" and p.get("architecture") == arch:
        print(m["digest"].removeprefix("sha256:"))
        break
' "$arch")"
  if [ -z "$hex" ]; then
    echo "release-image-digests: the registry's list for $ref has no linux/$arch image" >&2
    exit 1
  fi
  lines+=("$hex  $name@$tag/linux-$arch")
done
printf '%s\n' "${lines[@]}"
