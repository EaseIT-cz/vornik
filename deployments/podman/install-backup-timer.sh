#!/usr/bin/env bash
# install-backup-timer.sh <unit dir> <config dir> <bin dir> — the name the
# updater of 2026.12.7 calls after it has checked out this release. It installs
# what install-timer.sh installs for this release's own updater.
here=$(cd "$(dirname "$0")" && pwd)
bash "$here/install-timer.sh" vornik-backup on "$@"
bash "$here/install-timer.sh" vornik-deps off "$@"
exit 0
