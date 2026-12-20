#!/usr/bin/env bash
# install-backup-timer.sh — install and enable the daily scheduled backup
# (GitHub #1203; https://docs.vornik.io
# §4.2). Called by quickstart.sh and vornik-update.sh.
#
#   install-backup-timer.sh <unit dir> <config dir> <bin dir>
#
# If vornik-backup.service or vornik-backup.timer already exists in the unit
# directory, it writes neither and leaves both alone: an operator's own unit
# is never replaced. It never fails the caller: a problem is a warning.
set -uo pipefail
unit_dir=${1:?unit dir}
config_dir=${2:?config dir}
bin_dir=${3:?bin dir}
here=$(cd "$(dirname "$0")" && pwd)
src=${INSTALL_BACKUP_TIMER_SRC:-$here/systemd}               # test seam
systemctl_bin=${INSTALL_BACKUP_TIMER_SYSTEMCTL:-systemctl}  # test seam

if [ -e "$unit_dir/vornik-backup.service" ] || [ -e "$unit_dir/vornik-backup.timer" ]; then
	echo "a vornik-backup unit already exists in $unit_dir; left unchanged"
	exit 0
fi
mkdir -p "$unit_dir" || { echo "warning: cannot create $unit_dir; scheduled backups not installed" >&2; exit 0; }
# Both units are written to .new files first and moved into place together:
# a failure leaves neither unit behind, so the next run installs both
# (code review 5589 F1: a half-written pair would block every later run).
svc_new="$unit_dir/vornik-backup.service.new"
tmr_new="$unit_dir/vornik-backup.timer.new"
# cleanup may remove the final unit paths: the guard above ran first, so
# neither existed before this run and only this run can have written them.
cleanup() { rm -f "$svc_new" "$tmr_new" "$unit_dir/vornik-backup.service" "$unit_dir/vornik-backup.timer"; }
if ! { sed -e "s#@CONFIG_DIR@#$config_dir#g" -e "s#@BIN_DIR@#$bin_dir#g" \
		"$src/vornik-backup.service" > "$svc_new" &&
	install -m 0644 "$src/vornik-backup.timer" "$tmr_new" &&
	chmod 0644 "$svc_new" &&
	mv "$svc_new" "$unit_dir/vornik-backup.service" &&
	mv "$tmr_new" "$unit_dir/vornik-backup.timer"; } 2>/dev/null; then
	cleanup
	echo "warning: could not write the backup units to $unit_dir; nothing was left behind" >&2
	exit 0
fi
if "$systemctl_bin" --user daemon-reload >/dev/null 2>&1 &&
	"$systemctl_bin" --user enable --now vornik-backup.timer >/dev/null 2>&1; then
	echo "scheduled backups on: daily at 03:30 into retention.backup_dir (default ~/vornik-backups); turn off with: systemctl --user disable --now vornik-backup.timer"
else
	echo "warning: could not enable vornik-backup.timer; run: systemctl --user enable --now vornik-backup.timer" >&2
fi
exit 0
