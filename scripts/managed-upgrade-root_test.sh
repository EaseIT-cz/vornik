#!/usr/bin/env bash
# shellcheck disable=SC2016 # the stub and the pattern are literal script text
# managed-upgrade-root_test.sh — GitHub #1410 with real users: the managed
# upgrade runs as root while the daemon's user, who owns the data folder, tries
# to replace what a rollback restores. In a user namespace root and the
# daemon's user are two uids with their real rights, so no fake decides who may
# write where. rpm, systemctl and vornikctl are stand-ins.
#
# Found at: executor-e2e (a proof of this shape against the released script).
# Until 2027.1.0 the state folder was below the data folder, and the restore
# that root ran got the archive the daemon's user had put there.
set -u
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

if [ "${1:-}" != --in-namespace ]; then
  for tool in podman setpriv; do
    if ! command -v "$tool" >/dev/null 2>&1; then
      if [ "${CI:-}" = true ]; then echo "FAIL: managed-upgrade-root_test: $tool is absent and CI=true"; exit 1; fi
      echo "SKIP: managed-upgrade-root_test: $tool is absent, so the state folder was NOT tested with two users"; exit 0
    fi
  done
  if [ "$(id -u)" = 0 ]; then
    exec bash "${BASH_SOURCE[0]}" --in-namespace
  fi
  if ! podman unshare setpriv --reuid 1 --regid 1 --clear-groups true 2>/dev/null; then
    echo "SKIP: managed-upgrade-root_test: no user namespace with a second user here, so the state folder was NOT tested with two users"; exit 0
  fi
  exec podman unshare bash "${BASH_SOURCE[0]}" --in-namespace
fi

# From here uid 0 is root and uid 1 the daemon's user. That user has to reach
# the folders, so they are in /tmp and not below a private TMPDIR.
w=$(mktemp -d /tmp/managed-upgrade-root.XXXXXX) || exit 1
trap 'rm -rf "$w"' EXIT
chmod 0755 "$w"
fail=0
as_daemon() { setpriv --reuid 1 --regid 1 --clear-groups "$@"; }

mkdir -p "$w/bin" "$w/etc"
: > "$w/etc/managed-image"
echo x > "$w/new.rpm"; echo x > "$w/old.rpm"
cat > "$w/bin/rpm" <<'S'
#!/usr/bin/env bash
case "$1" in
  -K) echo "$2: digests signatures OK" ;;
  -qp) case "$4" in *new*) echo -n 2.0-1 ;; *) echo -n 1.0-1 ;; esac ;;
  -q) echo -n 1.0-1 ;;
  --eval) echo 1 ;;
esac
S
# The daemon's user acts when the snapshot is written, before the rollback.
cat > "$w/bin/vornikctl" <<S
#!/usr/bin/env bash
case "\$1 \$2" in
  "backup --out")
    echo "root's snapshot" > "\$3"
    setpriv --reuid 1 --regid 1 --clear-groups bash "$w/daemon-user.sh" "\$(dirname "\$3")" "\$(basename "\$3")" > "$w/planted" 2>/dev/null
    exit 0 ;;
  "restore --from") cat "\$3" > "$w/restored" ;;
  *) exit 1 ;;
esac
S
cat > "$w/daemon-user.sh" <<'S'
mv "$1" "$1.away" && mkdir "$1" && echo "the daemon user's archive" > "$1/$2" && echo planted
S
printf '#!/usr/bin/env bash\nexit 0\n' > "$w/bin/ok"
printf '#!/usr/bin/env bash\necho "  \\\\restrict RESTRICT_KEY"\n' > "$w/bin/psql"
# The new version never starts, so the upgrade rolls back.
printf '#!/usr/bin/env bash\ncase "$1" in start|is-active) exit 1 ;; esac\n' > "$w/bin/systemctl"
cat > "$w/bin/cpio" <<'S'
#!/usr/bin/env bash
cat > /dev/null
mkdir -p usr/bin && printf '#!/usr/bin/env bash\nexit 0\n' > usr/bin/vornik-enterprise && chmod +x usr/bin/vornik-enterprise
S
printf '#!/usr/bin/env bash\nshift 3; exec "$@"\n' > "$w/bin/runuser"
chmod 0755 "$w/bin/"*

upgrade() { # state folder
  env MU_STATE_DIR="$1" MU_OLD_STATE_DIR="$w/lib/vornik/upgrade" MU_STATE_TOP="$w" MU_MARKER_DIR="$w/etc" \
    MU_IMAGE_MARKER_LIB="$here/../packaging/scripts/image-marker.sh" MU_GATE="$w/bin/ok" MU_RPM="$w/bin/rpm" \
    MU_RPM2CPIO="$w/bin/ok" MU_CPIO="$w/bin/cpio" MU_SYSTEMCTL="$w/bin/systemctl" MU_VORNIKCTL="$w/bin/vornikctl" \
    MU_CURL="$w/bin/ok" MU_RUNUSER="$w/bin/runuser" MU_PSQL="$w/bin/psql" MU_HOLD_MARKER="$w/lib/vornik/start-held" \
    bash "$here/managed-upgrade.sh" --package "$w/new.rpm" --from-package "$w/old.rpm" > "$w/out" 2> "$w/err"
}
fresh() {
  rm -rf "${w:?}/lib" "$w/restored" "$w/planted"
  mkdir -p "$w/lib/vornik"; chown 1:1 "$w/lib/vornik"
}
bad() { echo "FAIL: managed-upgrade-root: $1"; sed 's/^/  /' "$w/out" "$w/err"; fail=1; }

# The attempt works where the daemon's user owns the parent; without this the
# cases below could pass because the stand-in did nothing.
fresh; mkdir "$w/lib/vornik/probe"
[ "$(as_daemon bash "$w/daemon-user.sh" "$w/lib/vornik/probe" x)" = planted ] || bad "the daemon's user could not replace a folder in its own"

# The folder the package ships: beside the data folder.
grep -qF ': "${MU_STATE_DIR:=/var/lib/vornik-upgrade}"' "$here/managed-upgrade.sh" || bad "the state folder is not /var/lib/vornik-upgrade"
fresh; upgrade "$w/lib/vornik-upgrade"
if [ "$(cat "$w/restored" 2>/dev/null)" = "root's snapshot" ] && [ ! -s "$w/planted" ]; then
  echo "managed-upgrade-root: the rollback restores root's own snapshot — OK"
else bad "the rollback did not restore root's own snapshot"; fi

# The folder of the earlier versions, below the data folder: refused.
fresh; upgrade "$w/lib/vornik/upgrade"
if [ ! -e "$w/restored" ] && [ ! -e "$w/planted" ] && grep -q '"step":"check".*belongs to uid 1, not to root' "$w/out"; then
  echo "managed-upgrade-root: a state folder below the daemon user's is refused — OK"
else bad "a state folder below the daemon user's was used"; fi

[ "$fail" = 0 ] && echo "managed-upgrade-root_test.sh: PASS"
exit "$fail"
