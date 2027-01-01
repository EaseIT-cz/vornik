#!/usr/bin/env bash
# install-timer.sh — install a user timer that Vornik ships, and turn it on or
# leave it off. There are two: the daily backup (GitHub #1203; scheduled backups
# design §4.2) and project dependencies (GitHub #1365; dependency provisioning
# design §8.15). Called by quickstart.sh and vornik-update.sh.
#
#   install-timer.sh <name> <on|off> <unit dir> <config dir> <bin dir>
#
# If <name>.service or <name>.timer already exists in the unit directory, it
# writes neither and leaves both alone: an operator's own unit is never
# replaced. It never fails the caller: a problem is a warning.
set -uo pipefail
name=${1:?unit name}
state=${2:?on or off}
unit_dir=${3:?unit dir}
config_dir=${4:?config dir}
bin_dir=${5:?bin dir}
here=$(cd "$(dirname "$0")" && pwd)
src=${INSTALL_TIMER_SRC:-$here/systemd}               # test seam
systemctl_bin=${INSTALL_TIMER_SYSTEMCTL:-systemctl}  # test seam

if [ -e "$unit_dir/$name.service" ] || [ -e "$unit_dir/$name.timer" ]; then
	echo "a $name unit already exists in $unit_dir; left unchanged"
	exit 0
fi
# Both paths go into a double-quoted string inside a single-quoted bash -c
# argument of a unit file, through sed: refuse what one of those would read
# as syntax rather than escape for all of them (GitHub #1231).
case "$config_dir$bin_dir" in
*[\"\'\\\$\`\#\&%]* | *$'\n'*)
	echo "warning: the config or bin path holds a quote or a special character; $name not installed" >&2
	exit 0 ;;
esac
mkdir -p "$unit_dir" || { echo "warning: cannot create $unit_dir; $name not installed" >&2; exit 0; }
# Both units are written to .new files first and moved into place together:
# a failure leaves neither unit behind, so the next run installs both
# (code review 5589 F1: a half-written pair would block every later run).
svc_new="$unit_dir/$name.service.new"
tmr_new="$unit_dir/$name.timer.new"
# cleanup may remove the final unit paths: the guard above ran first, so
# neither existed before this run and only this run can have written them.
cleanup() { rm -f "$svc_new" "$tmr_new" "$unit_dir/$name.service" "$unit_dir/$name.timer"; }
if ! { sed -e "s#@CONFIG_DIR@#$config_dir#g" -e "s#@BIN_DIR@#$bin_dir#g" \
		"$src/$name.service" > "$svc_new" &&
	install -m 0644 "$src/$name.timer" "$tmr_new" &&
	chmod 0644 "$svc_new" &&
	mv "$svc_new" "$unit_dir/$name.service" &&
	mv "$tmr_new" "$unit_dir/$name.timer"; } 2>/dev/null; then
	cleanup
	echo "warning: could not write the $name units to $unit_dir; nothing was left behind" >&2
	exit 0
fi
what=$(sed -n 's/^Description=//p' "$unit_dir/$name.timer")
if [ "$state" != on ]; then
	# A link from an earlier unit of this name would turn the new one on.
	"$systemctl_bin" --user disable "$name.timer" >/dev/null 2>&1 || true
	"$systemctl_bin" --user daemon-reload >/dev/null 2>&1 || true
	echo "installed, off: $what; turn on with: systemctl --user enable --now $name.timer"
elif "$systemctl_bin" --user daemon-reload >/dev/null 2>&1 &&
	"$systemctl_bin" --user enable --now "$name.timer" >/dev/null 2>&1; then
	echo "on: $what; turn off with: systemctl --user disable --now $name.timer"
else
	echo "warning: could not enable $name.timer; run: systemctl --user enable --now $name.timer" >&2
fi
exit 0
