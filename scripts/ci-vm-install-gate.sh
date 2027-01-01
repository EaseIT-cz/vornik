#!/usr/bin/env bash
# Installs scripts/ci-vm-run-gate.sh as the CI VM's run-gate.sh (GitHub
# #1144). Run it ON the VM, as e2e, from a checkout of the commit to install.
# It takes the gate lock, so it never changes the runner while a gate runs
# (bash reads a script by offset), and refuses with 75 when one does.
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
G=${GATE_HOME:-/home/e2e/gate}   # GATE_HOME: test seam
exec 9>"$G/gate.lock"
flock -n 9 || { echo "install-gate: a gate holds $G/gate.lock; try again when it ends" >&2; exit 75; }
new=$(mktemp "$G/run-gate.XXXXXX")
trap 'rm -f "$new"' EXIT
install -m 755 "$HERE/ci-vm-run-gate.sh" "$new"
mv "$new" "$G/run-gate.sh"
echo "install-gate: installed $(sha256sum "$G/run-gate.sh")"
