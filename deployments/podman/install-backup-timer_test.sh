#!/usr/bin/env bash
# install-backup-timer_test.sh — the installer writes both backup units when
# neither exists, and neither when either exists (GitHub #1203, found at
# production: the host had no scheduled backup). Lower because: the
# production observation was the absence of a timer; this drives the install
# script with a stubbed systemctl.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
printf '#!/bin/sh\necho "$*" >> "%s/systemctl.log"\n' "$tmp" > "$tmp/systemctl"; chmod +x "$tmp/systemctl"
export INSTALL_BACKUP_TIMER_SYSTEMCTL="$tmp/systemctl"
fail=0; check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }

u="$tmp/units"
bash "$here/install-backup-timer.sh" "$u" /cfg/vornik /bin/dir >/dev/null
check "both units written when neither exists" "[ -f $u/vornik-backup.service ] && [ -f $u/vornik-backup.timer ]"
check "the service names this install's paths" "grep -q '/cfg/vornik/shell-env.sh' $u/vornik-backup.service && grep -q '/bin/dir/vornikctl\" backup --scheduled' $u/vornik-backup.service"
check "no placeholder left" "! grep -q '@CONFIG_DIR@\|@BIN_DIR@' $u/vornik-backup.service"
check "the timer is enabled" "grep -q -- '--user enable --now vornik-backup.timer' $tmp/systemctl.log"

for existing in vornik-backup.service vornik-backup.timer; do
	v="$tmp/units-$existing"; mkdir -p "$v"; echo "operator's own" > "$v/$existing"
	: > "$tmp/systemctl.log"
	out=$(bash "$here/install-backup-timer.sh" "$v" /cfg/vornik /bin/dir)
	other=vornik-backup.timer; [ "$existing" = vornik-backup.timer ] && other=vornik-backup.service
	check "an existing $existing is left alone and the other is not written" "[ \"\$(cat $v/$existing)\" = \"operator's own\" ] && [ ! -e $v/$other ]"
	check "with an existing $existing nothing is enabled" "[ ! -s $tmp/systemctl.log ]"
	check "it says so" "grep -q 'left unchanged' <<<\"$out\""
done
# A failure after the service is written (the timer source is missing)
# leaves neither unit, so the next run installs both (code review 5589 F1).
w="$tmp/units-fail"; mkdir -p "$tmp/src-no-timer"
cp "$here/systemd/vornik-backup.service" "$tmp/src-no-timer/"
INSTALL_BACKUP_TIMER_SRC="$tmp/src-no-timer" bash "$here/install-backup-timer.sh" "$w" /cfg/vornik /bin/dir >/dev/null 2>&1
check "a failed install leaves neither unit nor a .new file" "[ -z \"\$(ls -A $w)\" ]"
bash "$here/install-backup-timer.sh" "$w" /cfg/vornik /bin/dir >/dev/null
check "the next run installs both" "[ -f $w/vornik-backup.service ] && [ -f $w/vornik-backup.timer ]"
exit $fail
