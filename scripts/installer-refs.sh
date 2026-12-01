#!/usr/bin/env bash
# installer-refs.sh [ROOT] — print the release ref each installer is stamped
# with, as exactly two lines:
#
#   podman=<DEFAULT_VORNIK_REF in deployments/podman/quickstart.sh>
#   macos=<REF default in deployments/macos/install.sh>
#
# The one reader of the format `make quickstart-stamp-ref` writes (GitHub
# #928, enterprise packaging design, Amendment 2026-11-27). release.yaml's
# installer gate, the release-notes lint check and the stamper's own
# verification all read the refs here, so the format has one reader. It only
# reads; tags, skips and messages belong to the callers. The first match of
# each expression wins, as the release gate's head -1 did (read with sed -n 1p, which reads to the end under pipefail). An installer that
# is missing is an error; one with no matching line prints an empty ref.
set -euo pipefail

root="${1:-.}"
podman="$root/deployments/podman/quickstart.sh"
macos="$root/deployments/macos/install.sh"
for f in "$podman" "$macos"; do
	[ -f "$f" ] || { echo "installer-refs: $f is missing" >&2; exit 1; }
done

podman_ref="$(sed -n 's/^DEFAULT_VORNIK_REF="\(.*\)"$/\1/p' "$podman" | sed -n 1p)"
# shellcheck disable=SC2016  # the ${...} is literal text in install.sh, matched by sed
macos_ref="$(sed -n 's/^REF="${VORNIK_REF:-\(.*\)}"$/\1/p' "$macos" | sed -n 1p)"
printf 'podman=%s\nmacos=%s\n' "$podman_ref" "$macos_ref"
