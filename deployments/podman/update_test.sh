#!/usr/bin/env bash
# update_test.sh — vornik-update.sh must survive checking out a new version of
# ITSELF.
#
# THE INCIDENT (2026-09-06). Step 2 of the updater runs
#
#     git -C "$REPO_DIR" checkout --quiet "$TARGET_REF"
#
# and the script being executed lives inside $REPO_DIR, so that line rewrites
# the file bash is reading. Bash reads a script lazily and seeks back to a
# saved byte offset after each command; once the file underneath changes, it
# resumes at that offset inside the NEW file and executes whatever byte lands
# there. Every CE upgrade whose vornik-update.sh changed size died there:
#
#     vornik-update.sh: line 200: F: command not found      (exit 127)
#
# 2026.8.x (13023 B) -> 2026.9.x (17612 B) and 2026.9.1 -> 2026.9.2 (20487 B)
# both did. Nothing after the checkout ran — no binary build, no image
# rebuild, no sidecar recreate, no cutover. And because the checkout HAD
# already moved, the operator's retry printed "Checkout already at target
# commit. Nothing to do." and exited 0: a wholly un-updated install reporting
# success, which is worse than the half-applied state contract C3 forbids.
#
# WHY NO EXISTING TEST CAUGHT IT. Every check in update_test.go is a
# strings.Contains over the script TEXT. TestUpdaterBuildsImagesBeforeCutover
# proves rebuild_images appears before the install line in the file; it never
# runs the file, so a defect that stops execution before reaching that code is
# invisible to all nine of them. This suite EXECUTES the script — that is the
# whole point of it existing alongside the Go one.
#
# Run: bash deployments/podman/update_test.sh
set -Eeuo pipefail
# No silent exit (#288, 2026-10-08): an errexit abort used to end the suite with
# no output, so `make test` showed only "FAILED: update_test.sh". Every abort
# that is not an explicit fail() now names its line and command. -E carries the
# trap into functions.
trap 'echo "FAIL: update_test.sh stopped by a failing command (exit $?) at line $LINENO: $BASH_COMMAND"' ERR

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
UPDATER="$HERE/vornik-update.sh"
[ -f "$UPDATER" ] || { echo "FAIL: $UPDATER not found"; exit 1; }

WORK="$(mktemp -d "${TMPDIR:-/tmp}/vornik-update-test.XXXXXX")"
FOREIGN=""
trap 'rm -rf "$WORK" ${FOREIGN:+"$FOREIGN"}' EXIT

# ---------------------------------------------------------------------------
# The two script versions. "old" is the real shipped script; "new" models the
# next release by inserting a comment block near the top, which is what shifts
# every byte offset below it. Simulating the release this way rather than
# pinning two git tags keeps the test hermetic and keeps it meaningful after
# the tags roll.
# ---------------------------------------------------------------------------
cp "$UPDATER" "$WORK/old.sh"
awk 'NR==2 { for (i = 0; i < 40; i++) print "# next release adds a line here, and every offset below it moves." } { print }' \
  "$UPDATER" > "$WORK/new.sh"
if [ "$(wc -c < "$WORK/old.sh")" -eq "$(wc -c < "$WORK/new.sh")" ]; then
  echo "FAIL: the fixture did not change the script size; the test would prove nothing"
  exit 1
fi

# ---------------------------------------------------------------------------
# A fake CE install: a checkout, a config, a bin dir, and stubs on PATH for
# everything the updater shells out to. The git stub does the one thing that
# matters — its `checkout` swaps old.sh for new.sh under the running script,
# exactly as the real one does.
# ---------------------------------------------------------------------------
REPO="$WORK/repo"
# The updater's private TMPDIR (audit 2026-10-12, #126): its re-exec copy goes
# here, never into a directory concurrent runs share.
PRIVATE_TMP="$WORK/tmp"
mkdir -p "$PRIVATE_TMP" "$REPO/.git" "$REPO/deployments/podman" "$REPO/.bin" "$WORK/bin" "$WORK/cfg" "$WORK/localbin" "$WORK/home"
cp "$WORK/old.sh" "$REPO/deployments/podman/vornik-update.sh"
chmod +x "$REPO/deployments/podman/vornik-update.sh"
printf 'listen: ":8080"\n' > "$WORK/cfg/config.yaml"
# The freshly built binaries. The later tests run through step 4's -version
# smoke check and the cutover, so the daemon answers like a real one.
printf '#!/usr/bin/env bash\necho "vornik 2026.9.3 (built 2026-09-06T00:00:00Z, community edition)"\n' > "$REPO/.bin/vornik"
: > "$REPO/.bin/vornikctl"
chmod +x "$REPO/.bin/vornik" "$REPO/.bin/vornikctl"

# The manifest emitter the updater builds in step 2. One always-on row, with
# the "-" placeholder in the target column (C8).
ROW='ghcr.io/easeit-cz/vornik-agent:latest\timages/vornik-agent/Containerfile\t-\t.\talways\n'
cat > "$REPO/.bin/vornik-images" <<EMIT
#!/usr/bin/env bash
# Stands in for the real emitter. With -obtain it prints only the rows that
# still need a LOCAL BUILD, which is the contract the updater relies on.
# OBTAIN_MODE=nothing models the obtain step having pulled everything.
if [ "\${1:-}" = -obtain ] && [ "\${OBTAIN_MODE:-}" = nothing ]; then
  exit 0
fi
printf '$ROW'
EMIT
chmod +x "$REPO/.bin/vornik-images"

BUILD_LOG="$WORK/podman-build.log"
: > "$BUILD_LOG"

cat > "$WORK/bin/git" <<GIT
#!/usr/bin/env bash
case "\$*" in
  *"checkout --quiet"*)
      # THE DEFECT UNDER TEST: checking out the target rewrites the script
      # that is running right now.
      cp "$WORK/new.sh" "$REPO/deployments/podman/vornik-update.sh"
      # The copy the run executes from must exist in the private TMPDIR
      # now, while it runs (it is made before anything else, so before the
      # checkout); check 4 reads this record as its denominator.
      ls -d "$PRIVATE_TMP"/vornik-update.* >> "$WORK/copies.log" 2>/dev/null
      touch "$WORK/.moved" ;;
  *"2026.9.8^{commit}"*)       echo ccccccc ;;
  *"dev^{commit}"*)            echo ddddddd ;;   # a branch named dev exists (review 8a63 F1)
  *"rev-parse --short HEAD"*)  { [ -f "$WORK/.moved" ] || [ -f "$WORK/.attarget" ]; } && echo bbbbbbb || echo aaaaaaa ;;
  *"rev-parse --short"*)       echo bbbbbbb ;;
  *"rev-parse HEAD"*)          echo bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb ;;
  *"rev-parse --verify"*)      echo bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb ;;
  *"tag -l"*)                  echo 2026.9.3 ;;
  *describe*)                  echo 2026.9.3 ;;
  *"log -1"*)                  echo 2026-09-06T00:00:00+00:00 ;;
  *) : ;;
esac
GIT

cat > "$WORK/bin/podman" <<PODMAN
#!/usr/bin/env bash
case "\$1" in
  run) case "\$*" in *--entrypoint=/bin/true*) echo agent-image >> "$WORK/order.log"; exit "\${WARM_RC:-0}" ;; esac ;;
  build)
    printf '%s\n' "\$*" >> "$BUILD_LOG"
    if [ "\${BUILD_FAILS:-}" = int ]; then
      echo new-working-container >> "$WORK/external"
      kill -INT "\$PPID"; sleep 2; exit 130
    fi
    if [ -n "\${BUILD_FAILS:-}" ]; then
      # An interrupted build leaves its buildah working container behind.
      echo new-working-container >> "$WORK/external"
      exit 1
    fi
    exit 0 ;;
  rm) printf '%s\n' "\${@: -1}" >> "$WORK/podman-rm.log"; exit 0 ;;
esac
case "\$*" in
  "ps -a --external"*) cat "$WORK/external" 2>/dev/null ;;
  "ps --format"*)   echo vornik-postgres ;;
  "image exists ghcr.io/easeit-cz/vornik-agent:latest") [ -n "\${WARM_RC:-}" ] ;;
  *"image exists"*) exit 1 ;;   # no deployed image -> the row must be rebuilt
  *psql*)           echo 176 ;;
  *"cp "*)          : > "\${@: -1}" ;;
  *)                : ;;
esac
PODMAN

cat > "$WORK/bin/systemctl" <<SYSTEMCTL
#!/usr/bin/env bash
case "\$*" in
  *" stop "*|*" start "*) printf '%s\n' "\$*" | awk '{print \$2}' >> "$WORK/order.log" ;;
esac
case "\$*" in
  *" show -p Type "*) echo "\${UNIT_TYPE:-notify}" ;;
  *" start "*) [ -n "\${START_FAILS:-}" ] && exit 1 ;;
  *" stop "*) [ -n "\${STOP_FAILS:-}" ] && exit 1 ;;
esac
exit 0
SYSTEMCTL
mkdir -p "$REPO/scripts"
# Step 4d's helper. The earlier tests stop at step 3b; the later ones run
# through the cutover, which needs it present.
printf '#!/usr/bin/env bash\ncat >/dev/null\nexit 0\n' > "$REPO/deployments/podman/recreate-sidecars.sh"
chmod +x "$REPO/deployments/podman/recreate-sidecars.sh"
cat > "$REPO/scripts/config-deploy.sh" <<DEPLOY
#!/usr/bin/env bash
echo deploy >> "$WORK/order.log"
printf '%s rev=%s\n' "\$*" "\${VORNIK_DEPLOY_REVISION:-}" > "$WORK/deploy.args"
DEPLOY
chmod +x "$REPO/scripts/config-deploy.sh"
printf '#!/usr/bin/env bash\nexit 0\n' > "$WORK/bin/curl"
chmod +x "$WORK/bin/git" "$WORK/bin/podman" "$WORK/bin/systemctl" "$WORK/bin/curl"

run_updater() {
  rm -f "$WORK/.moved" "$WORK/order.log" "$WORK/deploy.args" "$WORK/podman-rm.log" "$WORK/copies.log"; : > "$BUILD_LOG"
  # Fresh per invocation, so one run's leftover cannot satisfy the next one's
  # denominator (review 20261012-19ef F3).
  rm -rf "$PRIVATE_TMP"; mkdir -p "$PRIVATE_TMP"
  rm -rf "$WORK/home"/vornik-upgrade-backup-*
  [ -z "${EARLIER_BACKUP-}" ] || mkdir -m 0755 "$WORK/home/$EARLIER_BACKUP"
  cp "$WORK/old.sh" "$REPO/deployments/podman/vornik-update.sh"
  chmod +x "$REPO/deployments/podman/vornik-update.sh"
  env -u VORNIK_UPDATE_REEXEC -u VORNIK_UPDATE_COPY_DIR \
    PATH="${TEST_PATH:-$WORK/bin:$PATH}" HOME="$WORK/home" TMPDIR="$PRIVATE_TMP" OBTAIN_MODE="${OBTAIN_MODE-}" BUILD_FAILS="${BUILD_FAILS-}" \
    VORNIK_DIR="$REPO" VORNIK_CONFIG="$WORK/cfg/config.yaml" VORNIK_BIN_DIR="$WORK/localbin" \
    bash "$REPO/deployments/podman/vornik-update.sh" "$@" > "$WORK/out" 2>&1 || true
}

fail() { echo "FAIL: $*"; echo '--- updater output ---'; cat "$WORK/out"; exit 1; }

# ---------------------------------------------------------------------------
# 1. The regression itself: a checkout that rewrites the script must not
#    derail the run. Pre-fix this dies at the checkout with a nonsense
#    "command not found" and never reaches step 3b.
# ---------------------------------------------------------------------------
run_updater --yes --no-build

grep -q 'command not found\|syntax error\|unexpected end of file' "$WORK/out" && \
  fail "the checkout corrupted the running script — bash resumed at a stale byte
      offset inside the new file. vornik-update.sh must execute from a private
      copy so the file it reads cannot change underneath it."

grep -q 'Rebuilding container images' "$WORK/out" || \
  fail "the run never reached step 3b (image rebuild) after the checkout"

grep -q 'ghcr.io/easeit-cz/vornik-agent:latest' "$BUILD_LOG" || \
  fail "step 3b ran but built no image; podman build was never invoked for the manifest row"

grep -q -- '--target' "$BUILD_LOG" && \
  fail "the '-' placeholder was passed through as a real --target (C8)"

echo 'update: checkout-rewrites-self does not derail the run — OK'

# ---------------------------------------------------------------------------
# 2. The trap that hid it. A run that dies after the checkout leaves HEAD on
#    the target, so the retry must not report "nothing to do" on an install
#    that was never updated. Guard the exact string, so if the corruption ever
#    returns the second run cannot quietly absolve it.
# ---------------------------------------------------------------------------
if grep -q 'Nothing to do' "$WORK/out"; then
  fail "the first run must not short-circuit; it has real work to do"
fi

# HEAD moved during run 1; a second invocation now sees current == target.
env -u VORNIK_UPDATE_REEXEC -u VORNIK_UPDATE_COPY_DIR \
  PATH="$WORK/bin:$PATH" HOME="$WORK/home" TMPDIR="$PRIVATE_TMP" \
  VORNIK_DIR="$REPO" VORNIK_CONFIG="$WORK/cfg/config.yaml" VORNIK_BIN_DIR="$WORK/localbin" \
  bash "$REPO/deployments/podman/vornik-update.sh" --yes --no-build --check > "$WORK/out2" 2>&1 || true
grep -q 'already at the target commit' "$WORK/out2" || \
  fail "--check should report the checkout is at the target after run 1 moved it"

echo 'update: post-run --check reports the moved checkout — OK'

# ---------------------------------------------------------------------------
# 3. --help must still work from the re-exec'd copy: it reads its own comment
#    header out of "$0", and "$0" is the copy.
# ---------------------------------------------------------------------------
run_updater --help
grep -q 'safe in-place upgrade' "$WORK/out" || \
  fail "--help lost its comment header (the re-exec copy must carry it)"

echo 'update: --help works from the private copy — OK'

# ---------------------------------------------------------------------------
# 4. The private copy must not be left behind.
#
#    audit 2026-10-12 (#126): this check used to search the SHARED
#    ${TMPDIR:-/tmp}, where a concurrent run's live copy matched and failed
#    this run under parallel `make test`. Plant one, as that run would, and
#    the check must still pass. The EXIT trap removes it.
# ---------------------------------------------------------------------------
FOREIGN="$(mktemp -d "${TMPDIR:-/tmp}/vornik-update.foreign-XXXXXX")"
run_updater --yes --no-build
[ -s "$WORK/copies.log" ] || fail "no re-exec copy was seen in the private TMPDIR during the run;
      the leak check below would examine a directory the updater never used"
# Fault injection for update_suite_reason_test.go (#288): UPDATE_TEST_FAULT
# makes this suite abort here, deterministically, so that test can require the
# abort to say why. "vanish" removes the directory the leak check is about to
# list (a file vanishing under find, the incident's shape); "errexit" is any
# command failing under set -e, inside a function.
inject_fault() {
  case "${UPDATE_TEST_FAULT:-}" in
    vanish) rm -rf "$PRIVATE_TMP" ;;
    errexit) false ;;
  esac
}
inject_fault
# The copies left in this run's private TMPDIR, into $WORK/leaked. Not a
# pipeline in a command substitution: under pipefail a find that failed (its
# directory vanished) ended the suite silently (#288). It fails with find's
# own message instead.
list_own_copies() {
  find "$PRIVATE_TMP" -mindepth 1 -maxdepth 1 -name 'vornik-update.*' > "$WORK/leaked" 2> "$WORK/leaked.err" ||
    fail "the leak check could not list $PRIVATE_TMP: $(cat "$WORK/leaked.err")"
}
list_own_copies
[ ! -s "$WORK/leaked" ] || fail "the re-exec copy was left behind: $(head -5 "$WORK/leaked")"

# The check must still see a copy that IS left behind (#288 acceptance): plant
# one where this run's would be and list again.
mkdir "$PRIVATE_TMP/vornik-update.planted-leak"
list_own_copies
grep -q 'vornik-update.planted-leak' "$WORK/leaked" ||
  fail "the leak check did not report a copy left in the private TMPDIR; it would pass a real leak"
rm -rf "$PRIVATE_TMP/vornik-update.planted-leak"

echo 'update: the private copy is cleaned up — OK'

# ---------------------------------------------------------------------------
# 5. Stage 2 (design §S2.6 test 3). The updater builds exactly the rows
#    `vornik-images -obtain` hands it — no more, and no second opinion.
#
#    An image the obtain step already PULLED must not also be built. Before
#    Stage 2 this script carried its own revision-label comparison, which after
#    a pull compares a CE commit against an EE HEAD, never matches, and rebuilds
#    forever. Emitting nothing is how the obtain step says "I dealt with it".
# ---------------------------------------------------------------------------
OBTAIN_MODE=nothing run_updater --yes --no-build
if grep -q 'ghcr.io/easeit-cz/vornik-agent' "$BUILD_LOG"; then
  fail "the updater built an image the obtain step had already handled.
      A pulled image must not also be built — see design §S2.3."
fi
grep -q 'Images: 0 built locally' "$WORK/out" || \
  fail "the updater did not report an empty build set"
unset OBTAIN_MODE

echo 'update: an obtained image is not rebuilt — OK'

# A row that IS handed back must be built, or the fallback path is dead.
run_updater --yes --no-build
grep -q 'ghcr.io/easeit-cz/vornik-agent:latest' "$BUILD_LOG" || \
  fail "the updater did not build a row the obtain step handed back — the local-build
      fallback is contract C7 and must survive Stage 2"

echo 'update: a handed-back row is built — OK'

# ---------------------------------------------------------------------------
# 6. Issue #16 (2026-10-01): the rollback record took pre_upgrade_commit from
#    the checkout. After an interrupted run moved the checkout, the --force
#    recovery recorded the TARGET as the pre-upgrade commit and printed a
#    rollback to it. It must come from the installed binary (design §15.1).
# ---------------------------------------------------------------------------
installed() {
  printf '#!/usr/bin/env bash\necho "vornik %s (built 2026-09-27T16:46:04Z, community edition)"\n' "$1" > "$WORK/localbin/vornik"
  chmod +x "$WORK/localbin/vornik"
}
installed 2026.9.8
touch "$WORK/.attarget"
run_updater --yes --no-build --force
state=$(cat "$WORK/home"/vornik-upgrade-backup-*/STATE.txt 2>/dev/null || true)
grep -qx 'pre_upgrade_commit=ccccccc' <<<"$state" || \
  fail "STATE.txt must record the INSTALLED commit (ccccccc, from vornik 2026.9.8), got:
$state"
grep -qx 'checkout_head_at_start=bbbbbbb' <<<"$state" || fail "STATE.txt must record the checkout HEAD separately:
$state"
grep -q 'checkout ccccccc' "$WORK/out" || fail "the printed rollback must check out the installed commit"
# #1194 found at e2e-lane (the batch gate, 2026-12-21): a target older than
# the database image pin has no pg-image-step.sh; the update must go on and
# leave the database container alone, not stop.
grep -q 'does not manage the database image' "$WORK/out" || fail "a target without pg-image-step.sh must skip the database image step with a note"
grep -q 'checkout bbbbbbb' "$WORK/out" && fail "the printed rollback still checks out the target"
grep -qx 'pre_upgrade_version=2026.9.8' <<<"$state" || fail "STATE.txt must keep the version token itself:
$state"

# The form most installs carry between releases: git describe's -g<hex>,
# with and without -dirty (review 20261002-df9b F1, F6).
for v in 2026.10.1-3-g1a2b3c4 2026.10.1-3-g1a2b3c4-dirty; do
  installed "$v"
  run_updater --yes --no-build --force
  state=$(cat "$WORK/home"/vornik-upgrade-backup-*/STATE.txt 2>/dev/null || true)
  grep -qx 'pre_upgrade_commit=1a2b3c4' <<<"$state" || fail "$v must map to 1a2b3c4:
$state"
  grep -qx "pre_upgrade_version=$v" <<<"$state" || fail "STATE.txt must keep the token $v:
$state"
  grep -q 'checkout 1a2b3c4' "$WORK/out" || fail "the rollback for $v must check out 1a2b3c4"
done
echo 'update: the rollback record names the installed commit, not the checkout — OK'

# The checkout HAS a ref named dev (the git stub resolves it), so resolving the
# unstamped "dev" token would name an unrelated commit.
installed dev
run_updater --yes --no-build --force
state=$(cat "$WORK/home"/vornik-upgrade-backup-*/STATE.txt 2>/dev/null || true)
grep -qx 'pre_upgrade_commit=unknown' <<<"$state" || fail "an unmappable version must be recorded as unknown:
$state"
grep -qx 'pre_upgrade_version=dev' <<<"$state" || fail "STATE.txt must keep the dev token:
$state"
grep -q 'git -C .* checkout' "$WORK/out" && fail "no git checkout may be printed when the installed commit is unknown"
grep -q 'ddddddd' "$WORK/out" && fail "the dev token was resolved to the dev branch: a guessed rollback target"
echo 'update: an unknown installed commit prints no guessed rollback — OK'

# The early exit trusted the checkout too: at target, installed elsewhere,
# no --force, and it said "Nothing to do".
installed 2026.9.8
run_updater --yes --no-build
grep -q 'Nothing to do' "$WORK/out" && fail "the checkout is at target but the INSTALL is not; the run must proceed"
grep -q 'Rebuilding container images' "$WORK/out" || fail "the run did not proceed past the early exit"
echo 'update: an install behind its checkout is updated without --force — OK'
rm -f "$WORK/.attarget" "$WORK/localbin/vornik"

# ---------------------------------------------------------------------------
# 7. Issue #15 (2026-10-01): an interrupted build left buildah working
#    containers behind (~28 GB on a vfs host). The EXIT trap removes the ones
#    THIS run created, and never one that existed before (design §15.2).
# ---------------------------------------------------------------------------
echo old-working-container > "$WORK/external"
BUILD_FAILS=1 run_updater --yes --no-build
grep -qx 'new-working-container' "$WORK/podman-rm.log" 2>/dev/null || \
  fail "the working container this run left behind was not removed"
grep -q 'old-working-container' "$WORK/podman-rm.log" 2>/dev/null && \
  fail "a working container that predates the run was removed; it may be another build in progress"
grep -q 'old-working-container\|1 leftover' "$WORK/out" || fail "the pre-existing leftover is not reported"
echo 'update: a failed build cleans up only its own containers — OK'

# The reported trigger was an INTERRUPT, not a failed build (review 8a63 F4).
echo old-working-container > "$WORK/external"
BUILD_FAILS=int run_updater --yes --no-build
grep -qx 'new-working-container' "$WORK/podman-rm.log" 2>/dev/null || \
  fail "an interrupted (SIGINT) build left its working container behind"
grep -q 'old-working-container' "$WORK/podman-rm.log" 2>/dev/null && \
  fail "the interrupt cleanup removed a container that predates the run"
rm -f "$WORK/external"
echo 'update: an interrupted build cleans up only its own containers — OK'

# ---------------------------------------------------------------------------
# 8. Issue #15: with no skopeo, preflight says so (design §15.3). A PATH
#    holding only the stubs and the basic tools the script needs.
# ---------------------------------------------------------------------------
SANDBOX="$WORK/sandbox-bin"; mkdir -p "$SANDBOX"
for t in bash sh cat chmod cp cut date du env head id install mkdir mktemp rm sed sleep sort tr grep awk find wc dirname basename readlink realpath tail tee ls uname; do
  p=$(command -v "$t" 2>/dev/null) && ln -sf "$p" "$SANDBOX/$t"
done
TEST_PATH="$WORK/bin:$SANDBOX" run_updater --yes --no-build
grep -qi 'skopeo' "$WORK/out" || fail "a host without skopeo is not told that the agent image will be built instead of pulled"
echo 'update: a missing skopeo is named at preflight — OK'

# ---------------------------------------------------------------------------
# 9. Design §15.5: new config subtrees (agent-templates) never reached an
#    updated install. The cutover deploys them, preserve-existing, with the
#    service stopped, stamping the target revision.
# ---------------------------------------------------------------------------
run_updater --yes --no-build
[ -f "$WORK/deploy.args" ] || fail "the config assets were not deployed"
grep -q "^$WORK/cfg rev=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" "$WORK/deploy.args" || \
  fail "config-deploy got the wrong target or revision: $(cat "$WORK/deploy.args")"
[ "$(tr '\n' ' ' < "$WORK/order.log")" = "stop deploy start " ] || \
  fail "config deploy must run between stop and start, got: $(tr '\n' ' ' < "$WORK/order.log")"
echo 'update: the cutover deploys new config subtrees — OK'

# ---------------------------------------------------------------------------
# 10. GitHub #394 (2026-10-16): every run wrote a full pg_dump into
#     $HOME/vornik-upgrade-backup-<UTC>/ and nothing ever pruned one, so every
#     Art 17 erasure since a dump was undone in it. Found at: review (the Art 17
#     copies inventory). A successful run now stamps upgrade_completed_at into
#     STATE.txt and runs the INSTALLED vornikctl's pruner on the root it wrote
#     to; a run whose readiness fails does neither; a failing pruner is a
#     warning, never a failed upgrade (retention design §8.2.3, image-freshness
#     design §20). The pruning rules themselves are tested once, in Go
#     (internal/retention/upgrade_dumps_test.go).
# ---------------------------------------------------------------------------
cat > "$REPO/.bin/vornikctl" <<CTL
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "$WORK/vornikctl.log"
echo "\$1 \${VORNIK_API_URL:-}" >> "$WORK/vornikctl.url"
case "\$*" in
  "retention upgrade-dumps"*) echo "upgrade dumps in \$HOME: 1 examined, 0 pruned"; exit "\${PRUNE_EXIT:-0}" ;;
  doctor) echo "doctor-stub: 30 checks run"; exit "\${DOCTOR_EXIT:-0}" ;;
esac
exit 0
CTL
chmod +x "$REPO/.bin/vornikctl"

rm -f "$WORK/vornikctl.log"
( umask 022; EARLIER_BACKUP=vornik-upgrade-backup-20260101T000000Z run_updater --yes --no-build )
# #1726 (found at review): the folder with the database dump was open to every
# local user wherever the home directory is, and so were those of earlier updates.
modes=$(stat -c %a "$WORK/home"/vornik-upgrade-backup-* | tr '\n' ' ')
[ "$modes" = "700 700 " ] || fail "#1726: the backup folders have the modes $modes, want 700 700"
rm -rf "$WORK/home/vornik-upgrade-backup-20260101T000000Z"
echo 'update: only the user enters the backup folders — OK'
state=$(cat "$WORK/home"/vornik-upgrade-backup-*/STATE.txt 2>/dev/null || true)
grep -Eq '^upgrade_completed_at=[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$' <<<"$state" || \
  fail "a successful upgrade must stamp upgrade_completed_at=<RFC 3339 UTC> into STATE.txt, got:
$state"
grep -qx "retention upgrade-dumps --dir $WORK/home --apply" "$WORK/vornikctl.log" 2>/dev/null || \
  fail "a successful upgrade must run the installed vornikctl's dump pruner on \$HOME, got:
$(cat "$WORK/vornikctl.log" 2>/dev/null)"
grep -q 'upgrade dumps in' "$WORK/out" || fail "the pruner's summary is not printed"
# The pruner runs after readiness, i.e. after "Upgrade complete." is decided.
awk '/Upgrade complete/{c=NR} /upgrade dumps in/{p=NR} END{exit !(c && p && c < p)}' "$WORK/out" || \
  fail "the pruner must run after the upgrade is complete"

# #1216 (found at production 2026-12-21: the scraper ran, nothing registered
# it). A target without scraper.compose.yaml (Community) registers nothing;
# one with it registers the scraper daemon-wide (curl is stubbed to answer).
grep -q 'mcp-server-ensure' "$WORK/vornikctl.log" 2>/dev/null && \
  fail "a target without the scraper must not register one"
: > "$REPO/deployments/podman/scraper.compose.yaml"
rm -f "$WORK/vornikctl.log"
run_updater --yes --no-build
grep -q -- '--bearer-secret' "$WORK/vornikctl.log" && fail "no token is set here, so the entry must name none"
grep -q '^config mcp-server-ensure --config .* --name scraper --transport sse --url http://127.0.0.1:8787/sse' "$WORK/vornikctl.log" 2>/dev/null || \
  fail "a target with the scraper must register it daemon-wide, got:
$(cat "$WORK/vornikctl.log" 2>/dev/null)"
# #1711: an install that set the scraper's token gets an entry that sends it.
CFGD="$(dirname "$(sed -n 's/^config mcp-server-ensure --config \([^ ]*\) .*/\1/p' "$WORK/vornikctl.log")")"
case "$CFGD" in "$WORK"/*) ;; *) fail "the test's config is not in its own directory: $CFGD";; esac
mkdir -p "$CFGD/secrets"; echo 'SCRAPER_AUTH_TOKEN=t' > "$CFGD/secrets/scraper.env"; rm -f "$WORK/vornikctl.log"
run_updater --yes --no-build
rm -f "$REPO/deployments/podman/scraper.compose.yaml" "$CFGD/secrets/scraper.env"
grep -q '^config mcp-server-ensure .* --bearer-secret SCRAPER_AUTH_TOKEN' "$WORK/vornikctl.log" || fail "the entry does not name the token this install set"
echo 'update: a successful upgrade stamps STATE.txt and prunes old dumps — OK'

# A pruner that fails must not fail the upgrade.
rm -f "$WORK/vornikctl.log"
PRUNE_EXIT=3 run_updater --yes --no-build
grep -q 'Upgrade complete' "$WORK/out" || fail "a failing dump pruner turned a successful upgrade into a failure"
grep -q 'vornikctl retention upgrade-dumps' "$WORK/out" || fail "a failing pruner must be named with the command to re-run"
echo 'update: a failing dump pruner is a warning, not a failed upgrade — OK'

# Readiness fails: no stamp, no prune. curl always fails; sleep is a no-op so
# the 60-second wait loop does not slow the suite.
NOREADY="$WORK/bin-noready"; mkdir -p "$NOREADY"
printf '#!/usr/bin/env bash\nexit 7\n' > "$NOREADY/curl"
printf '#!/usr/bin/env bash\nexit 0\n' > "$NOREADY/sleep"
chmod +x "$NOREADY/curl" "$NOREADY/sleep"
rm -f "$WORK/vornikctl.log"
TEST_PATH="$NOREADY:$WORK/bin:$PATH" run_updater --yes --no-build
grep -q 'readiness check failed' "$WORK/out" || fail "the readiness-failure fixture did not fail readiness"
state=$(cat "$WORK/home"/vornik-upgrade-backup-*/STATE.txt 2>/dev/null || true)
grep -q '^upgrade_completed_at=' <<<"$state" && fail "a run whose readiness failed must not stamp upgrade_completed_at:
$state"
grep -q 'retention upgrade-dumps' "$WORK/vornikctl.log" 2>/dev/null && \
  fail "a run whose readiness failed must not prune dumps: its own dump is the rollback point"
echo 'update: a failed upgrade neither stamps nor prunes — OK'

# ---------------------------------------------------------------------------
# 11. GitHub #415 item 1 (found 2026-10-16 while fixing #394): the header and
#     UPDATING.md said step 6 "runs doctor", and the script never did — a
#     documented behaviour nothing implemented. A successful run now runs the
#     INSTALLED vornikctl's doctor after readiness; a failing doctor is a
#     warning naming the command, never a failed upgrade; a run whose
#     readiness fails never reaches it (image-freshness design §21).
# ---------------------------------------------------------------------------
rm -f "$WORK/vornikctl.log"
run_updater --yes --no-build
grep -qx 'doctor' "$WORK/vornikctl.log" 2>/dev/null || \
  fail "a successful upgrade must run the installed vornikctl doctor (step 6), got:
$(cat "$WORK/vornikctl.log" 2>/dev/null)"
grep -q 'doctor-stub: 30 checks run' "$WORK/out" || fail "the doctor's output is not printed"
awk '/Waiting for readiness/{r=NR} /doctor-stub/{d=NR} END{exit !(r && d && r < d)}' "$WORK/out" || \
  fail "doctor must run after readiness"
echo 'update: a successful upgrade runs doctor after readiness — OK'

rm -f "$WORK/vornikctl.log"
DOCTOR_EXIT=1 run_updater --yes --no-build
grep -q 'Upgrade complete' "$WORK/out" || fail "a failing doctor turned a successful upgrade into a failure"
grep -q 'upgrade dumps in' "$WORK/out" || fail "a failing doctor must not stop the dump pruner (step 7)"
grep -q "re-run: .*vornikctl doctor" "$WORK/out" || fail "a failing doctor must be named with the command to re-run"
echo 'update: a failing doctor is a warning, not a failed upgrade — OK'

rm -f "$WORK/vornikctl.log"
TEST_PATH="$NOREADY:$WORK/bin:$PATH" run_updater --yes --no-build
grep -qx 'doctor' "$WORK/vornikctl.log" 2>/dev/null && \
  fail "a run whose readiness failed must not run the post-cutover doctor"
echo 'update: a failed upgrade does not run the post-cutover doctor — OK'

# ---------------------------------------------------------------------------
# 12. GitHub #898: the shipped unit is Type=notify, so `systemctl start` fails
#     when the daemon exits or times out before READY=1. Under set -e that
#     used to end the run at the start line with no rollback printed. A start
#     that fails now prints the rollback, stamps nothing and prunes nothing.
#     An older Type=simple unit gets a warning naming the replacement.
# ---------------------------------------------------------------------------
rm -f "$WORK/vornikctl.log"
START_FAILS=1 run_updater --yes --no-build
grep -q 'did not start' "$WORK/out" || fail "a failed start must say the service did not start"
grep -q 'ROLLBACK:' "$WORK/out" || fail "a failed start must print the rollback"
grep -q 'start failed' "$WORK/out" || fail "a failed start must end the run with 'start failed'"
grep -q 'Upgrade complete' "$WORK/out" && fail "a failed start must not report the upgrade complete"
state=$(cat "$WORK/home"/vornik-upgrade-backup-*/STATE.txt 2>/dev/null || true)
grep -q '^upgrade_completed_at=' <<<"$state" && fail "a run whose start failed must not stamp upgrade_completed_at"
grep -q 'retention upgrade-dumps' "$WORK/vornikctl.log" 2>/dev/null && \
  fail "a run whose start failed must not prune dumps"
echo 'update: a start that fails prints the rollback — OK'

UNIT_TYPE=simple run_updater --yes --no-build
grep -q 'is Type=simple' "$WORK/out" || fail "a Type=simple unit must be warned about (#898)"
grep -q 'deployments/podman/systemd/vornik.service' "$WORK/out" || fail "the warning must name the shipped unit"
grep -q 'Upgrade complete' "$WORK/out" || fail "a Type=simple unit is a warning, not a failed upgrade"
run_updater --yes --no-build
grep -q 'is Type=' "$WORK/out" && fail "a Type=notify unit must not be warned about"
echo 'update: a Type=simple unit is warned about, a notify one is not — OK'

# ---------------------------------------------------------------------------
# 13. GitHub #1688 (2026-12-30): an update on a busy install. The updater holds
#     queued work and lets running steps finish through the idle gate, after the
#     checks of the new binary and before the sidecars. A gate that runs out of
#     time or cannot run never stops the update; an interrupted one does.
# ---------------------------------------------------------------------------
cat > "$REPO/scripts/deploy-idle-gate.sh" <<GATE
#!/usr/bin/env bash
echo gate >> "$WORK/order.log"
printf '%s key=%s url=%s ctl=%s\n' "\$*" "\${VORNIK_API_KEY:-}" "\${VORNIK_API_URL:-}" "\$(command -v vornikctl)" > "$WORK/gate.args"
exit "\${GATE_RC:-0}"
GATE
# shellcheck disable=SC2016 # the stub expands it, not this script
printf '#!/usr/bin/env bash\ncat >/dev/null\necho sidecars >> "%s/order.log"\nexit "${SIDECARS_RC:-0}"\n' "$WORK" > "$REPO/deployments/podman/recreate-sidecars.sh"
chmod +x "$REPO/scripts/deploy-idle-gate.sh" "$REPO/deployments/podman/recreate-sidecars.sh"
printf 'export VORNIK_API_KEY=key-from-shell-env\n' > "$WORK/cfg/shell-env.sh"
order() { tr '\n' ' ' < "$WORK/order.log"; }
unset VORNIK_API_KEY VORNIK_API_URL

run_updater --yes --no-build
[ "$(order)" = "gate sidecars stop deploy start " ] || fail "the gate must run before the sidecars and the stop, got: $(order)"
grep -q -- '--drain .*--rounds 40 .*--interval 15 ' "$WORK/gate.args" || fail "the default wait must be 10 minutes, got: $(cat "$WORK/gate.args")"
grep -q "key=key-from-shell-env url=http://localhost:8080 ctl=$REPO/.bin/vornikctl" "$WORK/gate.args" || \
  fail "the gate must use the install's key and the NEW vornikctl, got: $(cat "$WORK/gate.args")"
grep -q 'key-from-shell-env.* key=' "$WORK/gate.args" && fail "the API key is on the gate's command line"
grep -q 'key-from-shell-env' "$WORK/out" && fail "the updater printed the API key"

for rc in 3 1; do
  GATE_RC=$rc run_updater --yes --no-build
  [ "$(order)" = "gate sidecars stop deploy start " ] || fail "a gate that exits $rc must not stop the update, got: $(order)"
  grep -q 'continue after the restart' "$WORK/out" || fail "a gate that exits $rc must be reported"
done

GATE_RC=130 run_updater --yes --no-build
[ "$(order)" = "gate " ] || fail "an interrupted wait must stop the update before anything changes, got: $(order)"

run_updater --yes --no-build --drain-minutes 0
[ "$(order)" = "sidecars stop deploy start " ] || fail "--drain-minutes 0 must not wait, got: $(order)"
run_updater --yes --no-build --drain-minutes soon
if [ -s "$WORK/order.log" ] || ! grep -q 'whole number' "$WORK/out"; then fail "--drain-minutes must refuse a word"; fi

# GitHub #1690, found at production on 2026-12-30: the first start of a new agent
# image under keep-id held podman's lock for 8 minutes after the cutover.
printf 'runtime:\n  userns_mode: "keep-id"\n' >> "$WORK/cfg/config.yaml"
for rc in 0 1; do
  WARM_RC=$rc run_updater --yes --no-build
  [ "$(order)" = "agent-image gate sidecars stop deploy start " ] || fail "with keep-id the agent image must be prepared before the wait (exit $rc), got: $(order)"
done
grep -q 'could not start the agent image once' "$WORK/out" || fail "an agent image that cannot start must be reported"
printf 'listen: ":8080"\n' > "$WORK/cfg/config.yaml"

# GitHub #1690: on another port, the gate and the doctor asked 8080, where a
# different program answered.
printf 'VORNIK_SERVER_ADDRESS="0.0.0.0:18080" # moved\n' > "$WORK/cfg/vornik.env"
rm -f "$WORK/vornikctl.url"
run_updater --yes --no-build
grep -q 'url=http://localhost:18080 ' "$WORK/gate.args" || fail "the gate must ask the port the install serves, got: $(cat "$WORK/gate.args")"
grep -qx 'doctor http://localhost:18080' "$WORK/vornikctl.url" || fail "the doctor must ask the port the install serves, got: $(cat "$WORK/vornikctl.url" 2>/dev/null)"
rm -f "$WORK/cfg/vornik.env"

# A sidecar failure stops the update with the old daemon still running, so the
# work held for the cutover is released at once.
rm -f "$WORK/vornikctl.log"
SIDECARS_RC=1 run_updater --yes --no-build
[ "$(order)" = "gate sidecars " ] || fail "a failed sidecar step must stop the update, got: $(order)"
for call in 'daemon undrain' 'daemon undrain --tasks'; do
  grep -qx "$call" "$WORK/vornikctl.log" || fail "a failed sidecar step must run '$call', got: $(cat "$WORK/vornikctl.log" 2>/dev/null)"
done

# So does a stop that fails: the daemon still runs (review 80ea, finding 1).
rm -f "$WORK/vornikctl.log"
STOP_FAILS=1 run_updater --yes --no-build
grep -qx 'daemon undrain --tasks' "$WORK/vornikctl.log" || fail "a failed stop must release the held work"
# After the stop there is nothing to release.
rm -f "$WORK/vornikctl.log"
run_updater --yes --no-build
grep -q 'daemon undrain' "$WORK/vornikctl.log" && fail "a completed update has no hold to release"

# A target without the gate is updated as before.
rm -f "$REPO/scripts/deploy-idle-gate.sh"
run_updater --yes --no-build
[ "$(order)" = "sidecars stop deploy start " ] || fail "a target without the gate must still update, got: $(order)"
echo 'update: running work finishes before the cutover, within a limit — OK'

# ---------------------------------------------------------------------------
# 14. GitHub #1689 (2026-12-30): a database image step that cannot run was
#     found with the service stopped. It is asked first now.
# ---------------------------------------------------------------------------
cat > "$REPO/deployments/podman/pg-image-step.sh" <<STEP
#!/usr/bin/env bash
if [ "\$1" = --check ]; then echo check >> "$WORK/order.log"; exit "\${DB_CHECK_RC:-0}"; fi
echo database >> "$WORK/order.log"
STEP
chmod +x "$REPO/deployments/podman/pg-image-step.sh"
run_updater --yes --no-build
[ "$(order)" = "check sidecars stop database deploy start " ] || fail "the database step must be checked before the stop, got: $(order)"
DB_CHECK_RC=12 run_updater --yes --no-build
[ "$(order)" = "check " ] || fail "a database step that cannot run must stop the update with the service running, got: $(order)"
grep -q -- '--no-db-image' "$WORK/out" || fail "the refusal must name --no-db-image"
run_updater --yes --no-build --no-db-image
[ "$(order)" = "sidecars stop deploy start " ] || fail "--no-db-image must skip the check too, got: $(order)"
echo 'update: a database step that cannot run stops the update before the service — OK'

# ---------------------------------------------------------------------------
# 15. GitHub #1797 (2026-12-31, found at review): step 4b asked the new
#     binary's doctor and threw one of its rows away: the roles that the new
#     version stops from creating tasks. The row is shown before anything
#     changes, and never refuses the update. config_class_compat still does.
# ---------------------------------------------------------------------------
offline_doctor() { # STATUS of config_class_compat, STATUS of workflow_swarm_compat
  cat > "$WORK/offline.json" <<JSON
{"checks": [
  {"name": "config_class_compat", "status": "$1", "message": "class-message", "items": ["class-item"]},
  {"name": "workflow_swarm_compat", "status": "$2", "message": "2 role(s) may not delegate", "items": ["swarm a: role lead", "swarm b: role planner"]}
]}
JSON
}
cat > "$REPO/.bin/vornikctl" <<CTL
#!/usr/bin/env bash
case "\$*" in
  "doctor --help") echo "  --offline  check without the daemon" ;;
  "doctor --offline --json") cat "$WORK/offline.json"; exit 1 ;;
esac
CTL
offline_doctor ok warn
run_updater --yes --no-build
for text in '2 role(s) may not delegate' 'swarm a: role lead' 'swarm b: role planner'; do
  grep -qF "$text" "$WORK/out" || fail "#1797: step 4b must show the doctor's workflow_swarm_compat row, missing: $text"
done
awk '/swarm b: role planner/{r=NR} /Waiting for readiness/{w=NR} END{exit !(r && w && r < w)}' "$WORK/out" || \
  fail "#1797: the roles must be named before the cutover"
grep -q 'Upgrade complete' "$WORK/out" || fail "#1797: a role that may not delegate must not refuse the update"
offline_doctor ok ok
run_updater --yes --no-build
grep -q 'may not delegate' "$WORK/out" && fail "#1797: a row that is ok must not be shown"
offline_doctor fail warn
run_updater --yes --no-build
grep -q 'NOTHING SWAPPED' "$WORK/out" || fail "config_class_compat must still refuse the update"
grep -q 'swarm a: role lead' "$WORK/out" || fail "#1797: a refused update must name the roles too"
grep -q 'Upgrade complete' "$WORK/out" && fail "a refused update must not complete"
echo 'update: roles that may not delegate are named before the cutover — OK'

echo 'update_test.sh: PASS'
