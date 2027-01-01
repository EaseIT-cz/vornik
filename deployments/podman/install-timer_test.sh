#!/usr/bin/env bash
# install-timer_test.sh — the installer writes both backup units when
# neither exists, and neither when either exists (GitHub #1203, found at
# production: the host had no scheduled backup). Lower because: the
# production observation was the absence of a timer; this drives the install
# script with a stubbed systemctl.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
printf '#!/bin/sh\necho "$*" >> "%s/systemctl.log"\n' "$tmp" > "$tmp/systemctl"; chmod +x "$tmp/systemctl"
export INSTALL_TIMER_SYSTEMCTL="$tmp/systemctl"
fail=0; check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }

u="$tmp/units"
bash "$here/install-timer.sh" vornik-backup on "$u" /cfg/vornik /bin/dir >/dev/null
check "both units written when neither exists" "[ -f $u/vornik-backup.service ] && [ -f $u/vornik-backup.timer ]"
check "the service names this install's paths" "grep -q '/cfg/vornik/shell-env.sh' $u/vornik-backup.service && grep -q '/bin/dir/vornikctl\" backup --scheduled' $u/vornik-backup.service"
check "no placeholder left" "! grep -q '@CONFIG_DIR@\|@BIN_DIR@' $u/vornik-backup.service"
check "the timer is enabled" "grep -q -- '--user enable --now vornik-backup.timer' $tmp/systemctl.log"

for existing in vornik-backup.service vornik-backup.timer; do
	v="$tmp/units-$existing"; mkdir -p "$v"; echo "operator's own" > "$v/$existing"
	: > "$tmp/systemctl.log"
	out=$(bash "$here/install-timer.sh" vornik-backup on "$v" /cfg/vornik /bin/dir)
	other=vornik-backup.timer; [ "$existing" = vornik-backup.timer ] && other=vornik-backup.service
	check "an existing $existing is left alone and the other is not written" "[ \"\$(cat $v/$existing)\" = \"operator's own\" ] && [ ! -e $v/$other ]"
	check "with an existing $existing nothing is enabled" "[ ! -s $tmp/systemctl.log ]"
	check "it says so" "grep -q 'left unchanged' <<<\"$out\""
done
# A path that would break the unit's quoting is refused (GitHub #1231).
n=0
# shellcheck disable=SC2016 # the paths are literal text
for bad in "/cfg/o'brien" '/cfg/a"b' '/cfg/$HOME' '/cfg/a#b' '/cfg/a&b' '/cfg/a%b' '/cfg/a\b' '/cfg/a`b'; do
	q="$tmp/units-bad"; rm -rf "$q"
	bash "$here/install-timer.sh" vornik-backup on "$q" "$bad" /bin/dir >/dev/null 2>&1
	check "nothing installed for a config path number $((n += 1))" "[ ! -e $q ]"
done
x="$tmp/units-space"; bash "$here/install-timer.sh" vornik-backup on "$x" "/cfg/my vornik" /bin/dir >/dev/null
check "a path with a space installs" "grep -q '/cfg/my vornik/shell-env.sh' $x/vornik-backup.service"
# A failure after the service is written (the timer source is missing)
# leaves neither unit, so the next run installs both (code review 5589 F1).
w="$tmp/units-fail"; mkdir -p "$tmp/src-no-timer"
cp "$here/systemd/vornik-backup.service" "$tmp/src-no-timer/"
INSTALL_TIMER_SRC="$tmp/src-no-timer" bash "$here/install-timer.sh" vornik-backup on "$w" /cfg/vornik /bin/dir >/dev/null 2>&1
check "a failed install leaves neither unit nor a .new file" "[ -z \"\$(ls -A $w)\" ]"
bash "$here/install-timer.sh" vornik-backup on "$w" /cfg/vornik /bin/dir >/dev/null
check "the next run installs both" "[ -f $w/vornik-backup.service ] && [ -f $w/vornik-backup.timer ]"

# The dependency timer is installed and stays off (GitHub #1365): it downloads
# without a person looking.
: > "$tmp/systemctl.log"
d="$tmp/units-deps"
out=$(bash "$here/install-timer.sh" vornik-deps off "$d" /cfg/vornik /bin/dir)
check "both dependency units are written" "[ -f $d/vornik-deps.timer ] && grep -q '/cfg/vornik/shell-env.sh' $d/vornik-deps.service"
check "the service installs for every project and removes old trees" "grep -q '/bin/dir/vornikctl\" deps install --all --prune' $d/vornik-deps.service"
check "the dependency timer is not turned on" "! grep -q enable $tmp/systemctl.log"
check "a link left from an earlier, enabled unit is removed" "grep -q 'disable vornik-deps.timer' $tmp/systemctl.log"
check "it says how to turn it on" "grep -q 'systemctl --user enable --now vornik-deps.timer' <<<\"$out\""
# An upgrade runs the previous release's updater. 2026.12.7 calls the script by
# its old name, and skips it in silence when it is not there.
: > "$tmp/systemctl.log"
o="$tmp/units-old-name"
old="$here/install-backup-timer.sh"
[ -x "$old" ] && "$old" "$o" /cfg/vornik /bin/dir >/dev/null
check "the updater of 2026.12.7 gets both timers" "[ -f $o/vornik-backup.timer ] && [ -f $o/vornik-deps.timer ]"
check "and only the backup timer is on" "grep -q 'enable --now vornik-backup.timer' $tmp/systemctl.log && ! grep -q 'enable --now vornik-deps' $tmp/systemctl.log"
for caller in quickstart.sh vornik-update.sh; do
	check "$caller installs the backup timer on" "grep -q 'install-timer.sh\" vornik-backup on ' $here/$caller"
	check "$caller installs the dependency timer off" "grep -q 'install-timer.sh\" vornik-deps off ' $here/$caller"
done
exit $fail
