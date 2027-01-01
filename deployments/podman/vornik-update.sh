#!/usr/bin/env bash
#
# vornik-update.sh — safe in-place upgrade of a Community-Edition Vornik
# install created by the quickstart (deployments/podman/quickstart.sh).
#
# It mirrors the quickstart's topology exactly, so it is turnkey on a
# greenfield CE host:
#   - daemon runs ON THE HOST as a rootless `systemctl --user` service;
#   - binaries live in ~/.local/bin (vornik, vornikctl);
#   - PostgreSQL+pgvector runs in a rootless podman container (vornik-postgres);
#   - the daemon + CLI are rebuilt in an EPHEMERAL golang container (no host
#     Go toolchain), the same way the quickstart builds them.
#
# What it does, in order:
#   1. Backs up the DB (pg_dump), the current binaries, and config.yaml.
#   2. Fetches + checks out the target ref in the source checkout (~/vornik).
#   3. Rebuilds vornik + vornikctl in the golang container (version-stamped).
#   4. Smoke-checks the new binary (-version) before touching the service.
#   4b. Runs the NEW binary's config-class preflight against the DEPLOYED tree
#       and refuses the cutover on a dead step error class (2026-09-17: a
#       stale class flapped a daemon on Restart=on-failure).
#   4c. Holds queued tasks and waits up to 10 minutes for running work, then
#       recreates the sidecars of rebuilt images (4d). A step still running at
#       the limit is interrupted and continues after the restart (#1688).
#   5. Stops the service, installs the new binaries, deploys config assets
#      (scripts/config-deploy.sh: adds missing files, adds new shipped model
#      rows to an edited pricing.yaml without changing a line, brings a canonical file
#      nobody edited up to the release's version, never changes one you
#      edited or acknowledged), starts it. Under the shipped Type=notify unit
#      the start waits for READY=1; see UPDATING.md step 5.
#   6. Verifies /readyz, prints the DB migration version bump, runs the
#      installed `vornikctl doctor` (bounded at 300 s; a finding is a warning,
#      never a failed update).
#   7. Stamps the backup's STATE.txt as completed and prunes older database
#      dumps through the new vornikctl (keep 2; each kept 14 days after its
#      upgrade; retention.upgrade_dump_keep / upgrade_dump_grace_days).
#
# Every Vornik migration to date is additive (CREATE/ADD ... IF NOT EXISTS),
# so an upgrade does not drop data. A full DB dump is still taken every run;
# rollback commands are printed at the end.
#
# Usage:
#   ./vornik-update.sh                    # upgrade to the newest fetched tag (confirm prompt)
#   ./vornik-update.sh --ref 2026.8.0     # upgrade to a specific tag or commit
#   ./vornik-update.sh --ref origin/main  # track the tip of main instead of the newest tag
#   ./vornik-update.sh --yes              # skip the confirmation prompt (automation)
#   ./vornik-update.sh --no-build         # reuse binaries already in <repo>/.bin
#   ./vornik-update.sh --no-rebuild-images  # skip the image rebuild (see below)
#   ./vornik-update.sh --no-recreate-sidecars  # rebuild images but leave the
#                                              # scraper/broker containers on
#                                              # the old ones (see below)
#   ./vornik-update.sh --no-db-image      # leave the database on its current image (see UPDATING.md)
#   ./vornik-update.sh --drain-minutes 30 # wait longer for running work (default 10; 0: do not wait)
#   ./vornik-update.sh --force            # rebuild+reinstall even if the checkout already matches
#   ./vornik-update.sh --check            # only report current vs. available version, then exit
#   ./vornik-update.sh --allow-downgrade  # explicitly permit an older ancestor of the installed build
#   ./vornik-update.sh --yes --ack-upgrade-requirements=<target>
#                                         # unattended: confirm you have read and done
#                                         # the target's "Upgrade requirements" (below)
#
# UPGRADE REQUIREMENTS. A release that needs action before upgrading says so in
# an "Upgrade requirements" box in its release notes. Before changing anything,
# this script prints the box of every release newer than the installed one, read
# from the TARGET's notes, and needs an acknowledgement: interactively you type
# the target's name; with --yes you pass --ack-upgrade-requirements=<target>.
# --yes alone never skips it. --check prints them and exits. (#610)
# Bare branch names prefer fetched origin branches; tags and qualified refs keep
# their meaning. --yes and --force never imply --allow-downgrade. The ancestry
# guard cannot prove database/config compatibility for unknown or divergent builds.
#
# Do not build container images with another tool while an update runs: an
# interrupted update removes the buildah working containers that appeared
# during its image step, and cannot tell a concurrent build's apart.
#
# CONTAINER IMAGES ARE REBUILT BY DEFAULT.
#   Agent-side product code ships INSIDE the agent image — cmd/mcp-bridge,
#   cmd/agent-helper and images/vornik-agent/entrypoint.sh are baked in — so an
#   update that swaps only the daemon binary delivers half of any release that
#   changed both. That is not hypothetical: commit 356e74cd ("four agent tools
#   bypassed the per-role allowlist") changed internal/agenttools AND the agent
#   entrypoint, and every install updated with the old opt-in default got the
#   daemon half only, leaving the bypass reachable.
#
#   SINCE 2026-09-06 AN IMAGE IS PULLED WHERE THE RELEASE PUBLISHED ONE, and
#   built locally only when it did not, or when the registry cannot be reached.
#   `vornik-images -obtain` makes that decision and records which happened; this
#   script builds what it is handed. An update across a release that touched no
#   image inputs costs a digest comparison per image rather than a build.
#
#   Air-gapped hosts are unaffected: with no reachable registry they build
#   locally exactly as before. A host that already PULLED an image and later
#   loses network keeps that image rather than rebuilding over it — see
#   2026-08-28-packaged-image-provenance-design.md §S2.3.
#
#   --no-rebuild-images is honoured, but while images are stale `vornikctl
#   doctor` will report a WARNING on every run. That warning confirms the pin is
#   intentional; it is not a fault to be silenced.
#
# Tunables (env) — defaults match the quickstart:
#   VORNIK_DIR           source checkout            (default: $HOME/vornik)
#   VORNIK_BIN_DIR       install dir                (default: $HOME/.local/bin)
#   VORNIK_CONFIG        config file                (default: $HOME/.config/vornik/config.yaml)
#   VORNIK_SERVICE       user unit                  (default: vornik.service)
#   VORNIK_HTTP_PORT     UI/API port     (default: the one in vornik.env, else 8080)
#   VORNIK_PG_CONTAINER  postgres container         (default: vornik-postgres)
#   VORNIK_PG_DB/USER    database name / role       (default: vornik / vornik)
#   VORNIK_GO_IMAGE      build image                (default: docker.io/library/golang:1.26.12)
#
set -euo pipefail

# ---------------------------------------------------------------------------
# Run from a private copy — THIS SCRIPT CHECKS OUT A NEW VERSION OF ITSELF.
#
# Step 2 runs `git -C "$REPO_DIR" checkout "$TARGET_REF"`, and this file lives
# inside $REPO_DIR, so that line rewrites the file bash is reading. Bash reads a
# script lazily and seeks back to a saved byte offset after every command; once
# the file underneath changes, it resumes at that offset inside the NEW file and
# executes whatever byte lands there.
#
# Not theoretical (2026-09-06). Every CE upgrade whose vornik-update.sh changed
# size died at the checkout — 2026.8.x (13023 B) -> 2026.9.x (17612 B) and
# 2026.9.1 -> 2026.9.2 (20487 B) both did — with a nonsense error and exit 127.
# Nothing after the checkout ran: no binary build, no image rebuild, no sidecar
# recreate, no cutover. And because the checkout HAD moved, the operator's retry
# printed "Checkout already at target commit. Nothing to do." and exited 0 — an
# install that was never updated, reporting success. That is worse than the
# half-applied state contract C3 forbids, because nothing reports it.
# (2026-08-25-image-freshness-and-rebuild-on-update-design.md §13.)
#
# The copy is what makes the file bash reads immutable for the whole run. It is
# taken BEFORE anything else so no code path can reach the checkout without it.
if [[ -z "${VORNIK_UPDATE_REEXEC:-}" && -f "${BASH_SOURCE[0]}" ]]; then
  _copy_dir="$(mktemp -d "${TMPDIR:-/tmp}/vornik-update.XXXXXX")"
  cat "${BASH_SOURCE[0]}" > "$_copy_dir/vornik-update.sh"
  chmod +x "$_copy_dir/vornik-update.sh"
  # The copy carries the full comment header, so --help still works from it.
  export VORNIK_UPDATE_REEXEC="${BASH_SOURCE[0]}" VORNIK_UPDATE_COPY_DIR="$_copy_dir"
  exec bash "$_copy_dir/vornik-update.sh" "$@"
fi
# Every later exit must take the copy with it. The one other EXIT trap in this
# script (the rebuilt-rows tempfile) re-states this cleanup rather than
# replacing it — bash keeps a single EXIT trap, so a second `trap ... EXIT`
# silently drops the first.
if [[ -n "${VORNIK_UPDATE_COPY_DIR:-}" ]]; then
  trap 'rm -rf "$VORNIK_UPDATE_COPY_DIR"' EXIT
fi

# ---------------------------------------------------------------------------
# Settings (env-overridable; defaults match deployments/podman/quickstart.sh)
# ---------------------------------------------------------------------------
REPO_DIR="${VORNIK_DIR:-$HOME/vornik}"
BIN_DIR="${VORNIK_BIN_DIR:-$HOME/.local/bin}"
CONFIG="${VORNIK_CONFIG:-$HOME/.config/vornik/config.yaml}"
SERVICE="${VORNIK_SERVICE:-vornik.service}"           # rootless *user* unit
# The port this install serves: VORNIK_HTTP_PORT, else the one in vornik.env,
# else 8080 (#1690).
served_port() { sed -nE 's/^(export +)?VORNIK_SERVER_ADDRESS=[^#]*:([0-9]+)["'"'"']?[[:space:]]*(#.*)?$/\2/p' "$1" 2>/dev/null | tail -n 1 || true; }
HTTP_PORT="${VORNIK_HTTP_PORT:-$(served_port "$(dirname "$CONFIG")/vornik.env")}"
HTTP_PORT="${HTTP_PORT:-8080}"
READYZ_URL="${VORNIK_READYZ_URL:-http://localhost:${HTTP_PORT}/readyz}"
GO_IMAGE="${VORNIK_GO_IMAGE:-docker.io/library/golang:1.26.12}"

PG_CONTAINER="${VORNIK_PG_CONTAINER:-vornik-postgres}" # rootless podman container
PG_DB="${VORNIK_PG_DB:-vornik}"
PG_USER="${VORNIK_PG_USER:-vornik}"

# ---------------------------------------------------------------------------
# Args
# ---------------------------------------------------------------------------
TARGET_REF=""
ASSUME_YES=0
DO_BUILD=1
CHECK_ONLY=0
FORCE=0
ALLOW_DOWNGRADE=0
ACK_REQUIREMENTS=""
# Rebuilding images is what this script DOES, not an extra it can be asked for.
# The previous default (REBUILD_AGENT=0, opt-in via --rebuild-agent) is the
# defect this inversion fixes.
REBUILD_IMAGES=1
# A rebuilt image changes nothing already running: the scraper and broker
# sidecars keep the image they were created from until recreated (design §12,
# C5). Recreating them is part of the update; --no-recreate-sidecars opts out
# and says what is left stale.
RECREATE_SIDECARS=1
# The bundled Postgres moves to the image deps.compose.yaml pins, inside the
# cutover, with the collation rebuild a glibc change needs (#1194,
# pg-image-step.sh). --no-db-image leaves it on its current image.
DB_IMAGE=1
# How long step 4c waits for running work (#1688). 0 does not wait.
DRAIN_MINUTES=10
while [[ $# -gt 0 ]]; do
  case "$1" in
    --ref)          TARGET_REF="${2:-}"; shift 2 ;;
    --ref=*)        TARGET_REF="${1#*=}"; shift ;;
    --yes|-y)       ASSUME_YES=1; shift ;;
    --no-build)     DO_BUILD=0; shift ;;
    --check)        CHECK_ONLY=1; shift ;;
    --force)        FORCE=1; shift ;;
    --allow-downgrade) ALLOW_DOWNGRADE=1; shift ;;
    --ack-upgrade-requirements)
      [[ $# -ge 2 ]] || { echo "--ack-upgrade-requirements needs the target's name" >&2; exit 2; }
      ACK_REQUIREMENTS="$2"; shift 2 ;;
    --ack-upgrade-requirements=*) ACK_REQUIREMENTS="${1#*=}"; shift ;;
    --no-rebuild-images) REBUILD_IMAGES=0; shift ;;
    --no-recreate-sidecars) RECREATE_SIDECARS=0; shift ;;
    --no-db-image) DB_IMAGE=0; shift ;;
    --drain-minutes) DRAIN_MINUTES="${2:-}"; shift; [[ $# -eq 0 ]] || shift ;;
    --drain-minutes=*) DRAIN_MINUTES="${1#*=}"; shift ;;
    # Retained so cron wrappers and timers carrying the old flag keep working.
    # It is now the default, so the flag is a no-op with a nudge.
    --rebuild-agent) REBUILD_AGENT_DEPRECATED=1; shift ;;
    -h|--help)      grep -E '^#( |$)' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

[[ "$DRAIN_MINUTES" =~ ^(0|[1-9][0-9]{0,2})$ ]] \
  || { echo "--drain-minutes needs a whole number from 0 to 999" >&2; exit 2; }

REBUILD_AGENT_DEPRECATED="${REBUILD_AGENT_DEPRECATED:-0}"

c_blue=$'\033[1;36m'; c_yellow=$'\033[1;33m'; c_red=$'\033[1;31m'; c_off=$'\033[0m'
log()  { printf '%s==>%s %s\n' "$c_blue"   "$c_off" "$*"; }
warn() { printf '%s !!%s %s\n' "$c_yellow" "$c_off" "$*" >&2; }
die()  { printf '%sERROR:%s %s\n' "$c_red" "$c_off" "$*" >&2; exit 1; }

# vornikctl_here runs a command with the new vornikctl first on PATH and the
# install's own URL and key; the key stays in the environment, off every argv.
vornikctl_here() (
  set +eu # shell-env.sh is written for an interactive shell
  if [[ -z "${VORNIK_API_KEY:-}" && -r "$(dirname "$CONFIG")/shell-env.sh" ]]; then
    # shellcheck disable=SC1091
    . "$(dirname "$CONFIG")/shell-env.sh" >/dev/null 2>&1 || true
  fi
  export VORNIK_API_URL="${VORNIK_API_URL:-http://localhost:$HTTP_PORT}"
  PATH="$REPO_DIR/.bin:$PATH" "$@"
)
# release_held_work ends what step 4c left set, when the update stops with the
# old daemon still running. The EXIT trap calls it.
WORK_HELD=0
release_held_work() {
  [[ "$WORK_HELD" == 1 ]] || return 0
  WORK_HELD=0
  local call failed=0
  for call in "" --tasks; do
    # shellcheck disable=SC2086 # no word when empty
    vornikctl_here vornikctl daemon undrain $call >/dev/null 2>&1 || failed=1
  done
  [[ "$failed" == 0 ]] || warn "could not release the queued tasks and chat requests held for the update; both go on by themselves within 10 minutes"
}

pg() { podman exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$PG_DB" -tAc "$1" 2>/dev/null | tr -d '[:space:]'; }

# ---------------------------------------------------------------------------
# Preflight
# ---------------------------------------------------------------------------
log "Preflight checks"
for t in git curl systemctl podman install; do
  command -v "$t" >/dev/null 2>&1 || die "required tool not found: $t"
done
# skopeo resolves the published agent image's digest (design §15.3). Without
# it the update still works, by building, so this warns rather than fails; the
# words follow the obtain step's leave-or-build rule.
if ! command -v skopeo >/dev/null 2>&1; then
  warn "skopeo is not installed: the published agent image cannot be resolved, so it"
  warn "  will be built locally if this host has none, and an existing one is left as"
  warn "  it is. Install skopeo (e.g. apt install skopeo) to pull the published image."
fi
# Leftovers of an earlier interrupted build are reported, never removed here:
# they may be another tool's build in progress (design §15.2).
working_containers() {
  podman ps -a --external --format '{{.Names}}' 2>/dev/null | grep -- '-working-container$' || true
}
LEFTOVER_WORKING="$(working_containers)"
if [[ -n "$LEFTOVER_WORKING" ]]; then
  warn "$(wc -l <<<"$LEFTOVER_WORKING" | tr -d ' ') leftover buildah working container(s) from an earlier interrupted build:"
  warn "  $(tr '\n' ' ' <<<"$LEFTOVER_WORKING")"
  warn "  They hold image layers on disk. Remove them, if no build is running, with:"
  warn "  podman ps -a --external --format '{{.Names}}' | grep -- '-working-container\$' | xargs -r podman rm -f"
fi
[[ -d "$REPO_DIR/.git" ]] || die "source checkout not found at $REPO_DIR (set VORNIK_DIR, or install via the quickstart first)"
[[ -f "$CONFIG" ]]        || die "config not found at $CONFIG"
systemctl --user cat "$SERVICE" >/dev/null 2>&1 || die "user unit $SERVICE not found"
podman ps --format '{{.Names}}' | grep -x "$PG_CONTAINER" >/dev/null \
  || die "postgres container '$PG_CONTAINER' is not running (set VORNIK_PG_CONTAINER, or bring deps up: (cd $REPO_DIR/deployments/podman && podman compose -f deps.compose.yaml up -d))"

CURRENT_COMMIT="$(git -C "$REPO_DIR" rev-parse --short HEAD)"
CURRENT_DBVER="$(pg 'SELECT COALESCE(max(version),0) FROM migrations;')"

log "Fetching tags/commits from origin (non-destructive)"
git -C "$REPO_DIR" fetch --tags --prune origin >/dev/null 2>&1 || die "git fetch failed in $REPO_DIR"

# Default target = newest tag by creation date.
if [[ -z "$TARGET_REF" ]]; then
  TARGET_REF="$(git -C "$REPO_DIR" tag -l --sort=-creatordate | sed -n 1p)"
  [[ -n "$TARGET_REF" ]] || die "no tags found; pass --ref <tag-or-commit> (e.g. --ref origin/main)"
fi
# The name the operator knows the target by, before the rewrite below: what the
# upgrade-requirements acknowledgement must repeat (#610).
TARGET_LABEL="$TARGET_REF"
# A bare branch name must not select a stale local branch after a fetch (#64).
# Existing tags retain Git's tag-first precedence; qualified refs are deliberate.
if [[ "$TARGET_REF" != refs/* && ! "$TARGET_REF" =~ ^[0-9a-f]{7,40}$ ]] \
    && ! git -C "$REPO_DIR" show-ref --verify --quiet "refs/tags/$TARGET_REF" \
    && git -C "$REPO_DIR" show-ref --verify --quiet "refs/remotes/origin/$TARGET_REF"; then
  TARGET_REF="refs/remotes/origin/$TARGET_REF"
fi
git -C "$REPO_DIR" rev-parse --verify "$TARGET_REF^{commit}" >/dev/null 2>&1 \
  || die "target ref '$TARGET_REF' does not resolve to a commit"
TARGET_COMMIT="$(git -C "$REPO_DIR" rev-parse --short "$TARGET_REF^{commit}")"

# What is INSTALLED, read from the binary's own version (design §15.1, issue
# #16). The checkout is not the install: after an interrupted run, or a manual
# `git pull`, the checkout is already at the target while the old binary runs,
# and a rollback record taken from the checkout points at the target.
#
# Only the shapes this script and the quickstart stamp are mapped: a described
# commit (…-g<hex>[-dirty]), or a calendar version / bare hex that resolves in
# the checkout. Anything else, `dev` above all, is unknown WITHOUT a resolve
# attempt: `dev` is also a common branch name, and resolving it would produce
# exactly the guessed rollback target this exists to prevent.
installed_version() {
  [[ -x "$BIN_DIR/vornik" ]] || return 0
  "$BIN_DIR/vornik" -version 2>/dev/null | sed -n 1p | awk '{print $2}'
}
commit_of_version() {
  local v="$1" c
  if [[ "$v" =~ -g([0-9a-f]{7,40})(-dirty)?$ ]]; then
    echo "${BASH_REMATCH[1]}"
    return
  fi
  if [[ "$v" =~ ^20[0-9]{2}\.[0-9.]+$ || "$v" =~ ^[0-9a-f]{7,40}$ ]]; then
    if c="$(git -C "$REPO_DIR" rev-parse --short --verify --quiet "${v}^{commit}" 2>/dev/null)" && [[ -n "$c" ]]; then
      echo "$c"
      return
    fi
  fi
  echo unknown
}
INSTALLED_VERSION="$(installed_version)"
INSTALLED_COMMIT="$(commit_of_version "${INSTALLED_VERSION:-}")"

echo
echo "  current : installed ${INSTALLED_VERSION:-?} (commit $INSTALLED_COMMIT), checkout at $CURRENT_COMMIT   (DB migration v${CURRENT_DBVER:-?})"
echo "  target  : $TARGET_REF (commit $TARGET_COMMIT)"
echo

# Compare to the installed binary, never to a checkout that may already have
# moved. Resolve described-version hashes too: their object may not be local.
if [[ "$INSTALLED_COMMIT" == unknown ]] \
    || ! INSTALLED_FULL="$(git -C "$REPO_DIR" rev-parse --verify "$INSTALLED_COMMIT^{commit}" 2>/dev/null)"; then
  warn "downgrade safety could not be verified: installed commit is unavailable ($INSTALLED_COMMIT)."
else
  TARGET_FULL="$(git -C "$REPO_DIR" rev-parse --verify "$TARGET_REF^{commit}")" \
    || die "cannot resolve target commit for downgrade inspection"
  if [[ "$TARGET_FULL" != "$INSTALLED_FULL" ]]; then
    if git -C "$REPO_DIR" merge-base --is-ancestor "$TARGET_FULL" "$INSTALLED_FULL"; then
      if [[ "$ALLOW_DOWNGRADE" != 1 ]]; then
        die "target $TARGET_REF is older than installed $INSTALLED_VERSION; refusing downgrade. Use --allow-downgrade only for an intentional rollback after checking DB/config compatibility."
      fi
      warn "Intentional downgrade allowed; database/config compatibility is the operator's responsibility."
    else
      ANCESTRY_STATUS=$?
      [[ "$ANCESTRY_STATUS" == 1 ]] || die "git ancestry inspection failed (status $ANCESTRY_STATUS)"
    fi
  fi
fi

# Upgrade requirements (#610, design §23). Read from the TARGET's release notes
# without a checkout, for every release newer than the installed one: the newest
# tag that is an ancestor of the installed commit. Unknown installed commit: the
# helper shows every box, which is the safe failure. The helper is run from the
# checkout BEFORE step 2 moves it, so it is the same commit as this copy.
# Computed only for --check and for a run that will upgrade, never for a no-op.
REQUIREMENTS=""
INSTALLED_RELEASE=""
load_requirements() {
  if [[ -n "${INSTALLED_FULL:-}" ]]; then
    INSTALLED_RELEASE="$(git -C "$REPO_DIR" describe --tags --abbrev=0 "$INSTALLED_FULL" 2>/dev/null || true)"
  fi
  local notes_file="docs/public/release-notes/index.md" tree notes
  local helper="$REPO_DIR/deployments/podman/upgrade-requirements.sh"
  # Presence in the target's TREE, read separately from the blob: an absent
  # file (an old target) warns; anything else that fails refuses, so a git
  # error can never read as "no requirements".
  tree="$(git -C "$REPO_DIR" ls-tree --name-only "$TARGET_REF^{commit}" -- "$notes_file")" \
    || die "could not list the target's tree; refusing rather than skipping its upgrade requirements"
  if [[ -z "$tree" ]]; then
    warn "The target has no $notes_file, so its upgrade requirements cannot be"
    warn "  shown. Read the release notes of every release up to $TARGET_LABEL yourself."
    return 0
  fi
  notes="$(git -C "$REPO_DIR" show "$TARGET_REF^{commit}:$notes_file")" \
    || die "the target's release notes exist but could not be read; refusing rather than skipping its upgrade requirements"
  [[ -x "$helper" ]] \
    || die "upgrade-requirements.sh is missing from $REPO_DIR; refusing rather than skipping the upgrade requirements"
  REQUIREMENTS="$(printf '%s\n' "$notes" | "$helper" "$INSTALLED_RELEASE")" \
    || die "could not read the upgrade requirements from the target's release notes"
}
show_requirements() {
  [[ -n "$REQUIREMENTS" ]] || return 0
  echo
  warn "UPGRADE REQUIREMENTS from ${INSTALLED_RELEASE:-the installed build} to $TARGET_LABEL."
  warn "  Read every item and do what applies to this install BEFORE upgrading:"
  echo
  printf '%s\n' "$REQUIREMENTS"
  echo
}

if [[ "$CHECK_ONLY" == 1 ]]; then
  load_requirements
  show_requirements
  [[ "$CURRENT_COMMIT" == "$TARGET_COMMIT" ]] && log "Checkout is already at the target commit."
  exit 0
fi
if [[ "$INSTALLED_COMMIT" != unknown && "$INSTALLED_COMMIT" != "$CURRENT_COMMIT" ]]; then
  warn "The installed binary ($INSTALLED_VERSION, commit $INSTALLED_COMMIT) is not what the checkout holds ($CURRENT_COMMIT)."
fi
# The checkout matching the target says nothing about the install (§13.2): an
# install behind its checkout is updated without --force.
if [[ "$CURRENT_COMMIT" == "$TARGET_COMMIT" && "$FORCE" != 1 && "$INSTALLED_COMMIT" != unknown \
      && "$INSTALLED_COMMIT" != "$TARGET_COMMIT" ]]; then
  log "Checkout is at the target, but the installed binary is $INSTALLED_COMMIT; updating the install."
elif [[ "$CURRENT_COMMIT" == "$TARGET_COMMIT" && "$FORCE" != 1 ]]; then
  log "Checkout already at target commit. Nothing to do."
  warn "This compares the git checkout, not the installed binary. If you moved HEAD"
  warn "manually (e.g. 'git pull'), pass --force to rebuild + reinstall anyway."
  exit 0
fi

# The acknowledgement gate, after the "nothing to do" exits so a no-op run is
# never asked, and before the backup so a refusal changes nothing. --yes alone
# never passes it: the 2026-11-01 production upgrade was an agent's --yes.
load_requirements
if [[ -n "$REQUIREMENTS" ]]; then
  show_requirements
  if [[ -n "$ACK_REQUIREMENTS" ]]; then
    [[ "$ACK_REQUIREMENTS" == "$TARGET_LABEL" ]] \
      || die "--ack-upgrade-requirements=$ACK_REQUIREMENTS does not name the target ($TARGET_LABEL). An acknowledgement is for one target. NOTHING CHANGED."
  elif [[ "$ASSUME_YES" == 1 ]]; then
    die "the upgrade requirements above are not acknowledged, and --yes does not acknowledge them. Do what applies, then re-run with --ack-upgrade-requirements=$TARGET_LABEL. NOTHING CHANGED."
  else
    typed=""
    read -r -p "Type the target ($TARGET_LABEL) to confirm you have read these and done what applies: " typed || true
    [[ "$typed" == "$TARGET_LABEL" ]] \
      || die "upgrade requirements not acknowledged (expected '$TARGET_LABEL'). NOTHING CHANGED."
  fi
  log "Upgrade requirements acknowledged for $TARGET_LABEL"
fi

# Best-effort note on running tasks; step 4c waits for them.
INFLIGHT="$(pg "SELECT count(*) FROM tasks WHERE status IN ('RUNNING','LEASED');" || true)"
if [[ -n "${INFLIGHT:-}" && "$INFLIGHT" != "0" ]]; then
  if [[ "$DRAIN_MINUTES" == 0 ]]; then
    warn "$INFLIGHT task(s) are running now; the restart will interrupt them (--drain-minutes 0)."
  else
    log "$INFLIGHT task(s) are running now; before the cutover the update waits up to $DRAIN_MINUTES minute(s) for them (--drain-minutes)"
  fi
fi
if [[ "$ASSUME_YES" != 1 ]]; then
  read -r -p "Proceed with in-place upgrade to $TARGET_REF? [y/N] " ans
  [[ "$ans" =~ ^[Yy]$ ]] || { echo "aborted."; exit 0; }
fi

# ---------------------------------------------------------------------------
# 1. Backup (DB dump + binaries + config)
# ---------------------------------------------------------------------------
BK="$HOME/vornik-upgrade-backup-$(date -u +%Y%m%dT%H%M%SZ)"
# The dump holds every project's data, so only this user enters the folder. Not
# a umask for the whole script: the checkout and the image builds need theirs.
# The folders of earlier updates were open until 2027.1.0 (#1726).
mkdir -m 0700 "$BK" || die "cannot create the backup folder $BK. NOTHING CHANGED."
chmod 0700 "$HOME"/vornik-upgrade-backup-*/ 2>/dev/null \
  || warn "could not close every $HOME/vornik-upgrade-backup-* folder to other users; look at them with ls -ld"
log "Backing up to $BK"
DUMP="vornik-${PG_DB}-$(date -u +%Y%m%d).dump"
podman exec "$PG_CONTAINER" pg_dump -U "$PG_USER" -d "$PG_DB" --format=custom --file="/tmp/$DUMP"
podman cp "$PG_CONTAINER:/tmp/$DUMP" "$BK/$DUMP"
podman exec "$PG_CONTAINER" rm -f "/tmp/$DUMP"
[[ -f "$BIN_DIR/vornik" ]]    && cp -a "$BIN_DIR/vornik"    "$BK/vornik.prev"
[[ -f "$BIN_DIR/vornikctl" ]] && cp -a "$BIN_DIR/vornikctl" "$BK/vornikctl.prev"
cp -a "$CONFIG" "$BK/config.yaml"
cat > "$BK/STATE.txt" <<EOF
pre_upgrade_commit=$INSTALLED_COMMIT
pre_upgrade_version=${INSTALLED_VERSION:-unknown}
checkout_head_at_start=$CURRENT_COMMIT
pre_upgrade_db_version=$CURRENT_DBVER
target_ref=$TARGET_REF
target_commit=$TARGET_COMMIT
EOF
log "Backup complete ($(du -h --apparent-size "$BK/$DUMP" | cut -f1) DB dump + binaries + config)"

# ---------------------------------------------------------------------------
# 2 & 3. Checkout target and rebuild in the golang container (mirrors the
#        quickstart's build exactly: same image, mounts, caches, ldflags).
# ---------------------------------------------------------------------------
git -C "$REPO_DIR" checkout --quiet "$TARGET_REF"
# Resolved OUTSIDE the DO_BUILD branch: step 3b stamps VORNIK_VERSION on every
# image it rebuilds, and rebuilding images is not conditional on rebuilding
# binaries. While this sat inside the branch, `--no-build` died at the first
# image with "VERSION: unbound variable" (set -u) — invisible until the
# re-exec fix let any run reach step 3b at all.
VERSION="$(git -C "$REPO_DIR" describe --tags --always 2>/dev/null || echo dev)"
if [[ "$DO_BUILD" == 1 ]]; then
  log "Rebuilding vornik + vornikctl in $GO_IMAGE (first run downloads modules, ~2-3 min)"
  mkdir -p "$REPO_DIR/.bin"
  BUILD_DATE="$(git -C "$REPO_DIR" log -1 --format=%cI 2>/dev/null || date -u +%Y-%m-%dT%H:%M:%SZ)"
  LDFLAGS="-X main.Version=${VERSION} -X main.BuildDate=${BUILD_DATE}"
  podman run --rm \
    --security-opt label=disable \
    -v "$REPO_DIR":/src \
    -v "$REPO_DIR/.bin":/out \
    -v vornik-go-build-cache:/root/.cache/go-build \
    -v vornik-go-mod-cache:/go/pkg/mod \
    -w /src \
    -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
    "$GO_IMAGE" \
    sh -c "go build -ldflags=\"$LDFLAGS\" -o /out/vornik ./cmd/vornik && go build -ldflags=\"$LDFLAGS\" -o /out/vornikctl ./cmd/vornikctl && go build -o /out/vornik-images ./cmd/vornik-images" \
    || die "build failed (nothing swapped). Retry, or build on a host with Go: (cd $REPO_DIR && go build -o $BIN_DIR/vornik ./cmd/vornik)"
else
  log "--no-build: reusing existing binaries in $REPO_DIR/.bin"
  [[ -x "$REPO_DIR/.bin/vornik" && -x "$REPO_DIR/.bin/vornikctl" ]] \
    || die "$REPO_DIR/.bin/vornik{,ctl} missing; drop --no-build"
fi

# ---------------------------------------------------------------------------
# 3b. Rebuild container images that drifted from the target commit.
#
#     BEFORE the cutover, and FATAL on failure. The original script rebuilt the
#     agent AFTER installing the new binaries and merely warn()ed, so a failed
#     rebuild left a NEW daemon running an OLD image — manufacturing exactly the
#     half-applied state a rebuild is meant to prevent. Everything that can fail
#     must fail while the old install is still intact.
#
#     Which images get rebuilt comes from the manifest (internal/imagemanifest,
#     emitted by cmd/vornik-images), never a list maintained here: a hardcoded
#     list is how the cluster tags ended up with no builder at all, and how the
#     scraper and broker images ended up covered by no update path.
# ---------------------------------------------------------------------------
# Since 2026-09-06 the DECISION is Go's, not this script's.
#
# `vornik-images -obtain` resolves each deployable image, pulls by digest what
# the release published, records what this host obtained (contract C5), and
# prints only the rows that still need a LOCAL BUILD — in the same five columns
# this loop already read. What used to live here was a second implementation of
# the skip rule, and it was the WRONG one after Stage 2: it compared an image's
# revision label against `git rev-parse HEAD`, and a pulled image carries the CE
# commit it was built from, which an EE HEAD never equals. See
# 2026-08-28-packaged-image-provenance-design.md §S2.3.
rebuild_images() {
  local emitter="$REPO_DIR/.bin/vornik-images"
  [[ -x "$emitter" ]] || die "image manifest emitter missing at $emitter (re-run without --no-build)"

  local target_rev built=0
  target_rev="$(git -C "$REPO_DIR" rev-parse HEAD)"

  local rows
  rows="$(cd "$REPO_DIR" && "$emitter" -obtain)" \
    || die "obtaining container images failed — nothing swapped, the running install is untouched"

  local tag containerfile target context condition
  while IFS=$'\t' read -r tag containerfile target context condition; do
    [[ -n "$tag" ]] || continue

    log "  $tag — building (condition: $condition)"
    local -a build_args=(
      build -f "$REPO_DIR/$containerfile"
      --build-arg "VORNIK_REVISION=$target_rev"
      --build-arg "VORNIK_VERSION=$VERSION"
      --build-arg "VORNIK_UID=$(id -u)"
      --build-arg "VORNIK_GID=$(id -g)"
      -t "$tag"
    )
    # The emitter prints "-" for a single-stage image so that no column is
    # ever empty — bash's tab-IFS read collapses an empty column and shifts
    # everything after it (design §12 C8). Anything else is a real --target.
    [[ -n "$target" && "$target" != "-" ]] && build_args+=(--target "$target")
    build_args+=("$REPO_DIR/$context")

    podman "${build_args[@]}" \
      || die "image build failed for $tag — nothing swapped, the running install is untouched"
    built=$((built + 1))
    # Remember the row: the containers created from this tag are recreated
    # in step 4d, and only those.
    #
    # A PULLED image is deliberately NOT here. The only registry-pinned image is
    # the agent, whose containers are the warm pool — drained by the cutover
    # restart (design §5). The sidecars that step 4d exists for are host-built,
    # so they arrive through this loop as they always did.
    printf '%s\t%s\t%s\t%s\t%s\n' "$tag" "$containerfile" "$target" "$context" "$condition" >> "$REBUILT_ROWS"
  done <<< "$rows"

  log "Images: $built built locally (obtain decisions above)"
}
REBUILT_ROWS="$(mktemp)"
# Working containers that exist NOW are never removed (design §15.2). This is
# the re-exec'd copy, after the checkout, so this trap is the one that fires.
WORKING_BEFORE="$(working_containers)"
remove_new_working_containers() {
  local c
  while IFS= read -r c; do
    [[ -n "$c" ]] || continue
    grep -qxF -- "$c" <<<"$WORKING_BEFORE" && continue
    podman rm -f "$c" >/dev/null 2>&1 && warn "removed build container $c left by this run"
  done <<<"$(working_containers)"
}
# Re-states the private-copy cleanup: bash keeps ONE EXIT trap, so this
# replaces the one set at the top rather than adding to it. INT and TERM exit
# explicitly so an interrupt (the reported trigger) runs it.
trap 'release_held_work; remove_new_working_containers; rm -f "$REBUILT_ROWS"; rm -rf "${VORNIK_UPDATE_COPY_DIR:-/nonexistent}"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [[ "$REBUILD_IMAGES" == 1 ]]; then
  log "Rebuilding container images that drifted from $TARGET_REF"
  if [[ "$REBUILD_AGENT_DEPRECATED" == 1 ]]; then
    warn "--rebuild-agent is deprecated: rebuilding is now the default. Drop the"
    warn "  flag from wrapper scripts at your next maintenance window."
  fi
  rebuild_images
else
  warn "--no-rebuild-images: container images are NOT being rebuilt."
  warn "  Agent-side code (mcp-bridge, agent-helper, the agent entrypoint) ships"
  warn "  INSIDE those images, so this install may end up running a different"
  warn "  release than its daemon. While they are stale, 'vornikctl doctor'"
  warn "  reports a WARNING on every run — that confirms the pin is intentional,"
  warn "  it is not a fault to be silenced."
fi

# ---------------------------------------------------------------------------
# 4. Smoke-check the freshly built binary BEFORE touching the service.
#    A static binary that can't even print its version is broken (bad build,
#    arch mismatch); catching it here means we never swap it in.
# ---------------------------------------------------------------------------
NEW_VER_LINE="$("$REPO_DIR/.bin/vornik" -version 2>&1 | sed -n 1p || true)"
grep -qi vornik <<<"$NEW_VER_LINE" || die "new binary failed its -version smoke check: '$NEW_VER_LINE' (nothing swapped)"
log "New binary: $NEW_VER_LINE"

# ---------------------------------------------------------------------------
# 4b. Config-class preflight with the NEW binary, against the DEPLOYED tree.
#
#     The strict loader refuses an unknown step error class and the refusal is
#     fatal to the WHOLE daemon, not scoped to the offending workflow. On
#     2026-09-17 a service started on a HEAD build whose class set had shed
#     `container_non_zero_exit`, failed, and then flapped on
#     Restart=on-failure until stopped.
#
#     The tree was valid for the OLD binary, so no check running before the
#     swap could have known — which is why this runs the NEW binary's doctor,
#     here, rather than relying on step 6's doctor, which runs AFTER the swap
#     and can only diagnose what already happened.
#
#     Advisory when the check cannot run (an older binary without it, or no
#     config dir): a preflight that blocks upgrades because it cannot evaluate
#     itself is worse than the drift it looks for.
#
#     The same report names the roles that the new version stops from creating
#     tasks (workflow_swarm_compat, #1797). They are shown, and the update goes
#     on: the daemon starts with them.
# ---------------------------------------------------------------------------
if "$REPO_DIR/.bin/vornikctl" doctor --help 2>&1 | grep -- --offline >/dev/null; then
    CLASS_OUT="$("$REPO_DIR/.bin/vornikctl" doctor --offline --json 2>/dev/null || true)"
    ROLES_OUT="$(python3 - "$CLASS_OUT" <<'PYEOF' 2>/dev/null || true
import json, sys
for check in json.loads(sys.argv[1]).get("checks", []):
    if check.get("name") == "workflow_swarm_compat" and str(check.get("status", "")).lower() in ("warn", "warning"):
        print("\n    ".join([check.get("message", "")] + check.get("items", [])))
PYEOF
)"
    [[ -z "$ROLES_OUT" ]] || warn "The new version's doctor warns about roles that create tasks (the update goes on):
    $ROLES_OUT"
    if grep -q '"config_class_compat"' <<<"$CLASS_OUT" 2>/dev/null; then
        if python3 - "$CLASS_OUT" <<'PYEOF' 2>/dev/null; then
import json, sys
try:
    report = json.loads(sys.argv[1])
except Exception:
    sys.exit(1)
# The OFFLINE doctor's vocabulary is lowercase ("ok"/"fail"/"skipped"); the
# ONLINE one is uppercase ("OK"/"ERROR"/"SKIPPED"). This first matched only
# "ERROR" and so would never have fired on the path it actually invokes —
# caught by testing the NEGATIVE case, not the happy one. Accept both, because
# which vocabulary `doctor --offline` emits is not this script's business.
for check in report.get("checks", []):
    if check.get("name") != "config_class_compat":
        continue
    if str(check.get("status", "")).lower() in ("fail", "error"):
        print(check.get("message", ""))
        for item in check.get("items", []):
            print("  " + item)
        sys.exit(0)
sys.exit(1)
PYEOF
            die "config-class preflight FAILED: the deployed config tree names a step error class or an output reference the NEW binary rejects. The daemon would fail to start and flap after the swap. Fix the named workflow(s), then re-run. NOTHING SWAPPED."
        fi
        log "Config-class preflight: the new binary accepts the deployed tree"
    else
        log "Config-class preflight: new binary has no config_class_compat check, skipping"
    fi
else
    log "Config-class preflight: new vornikctl has no doctor --offline, skipping"
fi

# ---------------------------------------------------------------------------
# 4b2. Can the database image step run (#1689)? Asked before anything waits or
#      stops: an install whose compose file does not render used to find out
#      with the service down.
# ---------------------------------------------------------------------------
# A target older than the pin (a rollback, or an upgrade to an older tag) has
# no step script: that release does not manage the database image, so the
# container is left as it is (design §2.2, amended 2026-12-21).
if [[ "$DB_IMAGE" == 1 && ! -x "$REPO_DIR/deployments/podman/pg-image-step.sh" ]]; then
  log "$TARGET_LABEL does not manage the database image (no pg-image-step.sh); the database container is left as it is"
  DB_IMAGE=0
fi
if [[ "$DB_IMAGE" == 1 ]] \
   && ! VORNIK_PG_CONTAINER="$PG_CONTAINER" VORNIK_PG_USER="$PG_USER" \
        "$REPO_DIR/deployments/podman/pg-image-step.sh" --check "$REPO_DIR/deployments/podman"; then
  die "the database image step cannot run (its messages above say why) — nothing swapped, $SERVICE still runs. Fix it, or leave the database on its image with --no-db-image."
fi

# ---------------------------------------------------------------------------
# 4b3. Start the new agent image once, while the old service still works. With
#      keep-id, rootless podman copies the whole image with other file owners at
#      its first start and holds its storage lock meanwhile: 8 minutes on a slow
#      disk, in which no task started and this script hung (#1690, 2026-12-30).
#      Best effort: what fails here fails later with a better message.
# ---------------------------------------------------------------------------
AGENT_REF=ghcr.io/easeit-cz/vornik-agent:latest
if grep -Eiq '^[[:space:]]+userns_mode:[[:space:]]*"?keep-id' "$CONFIG" && podman image exists "$AGENT_REF" 2>/dev/null; then
  log "Preparing the agent image; its first start copies it, which takes minutes on a slow disk"
  bounded=()
  if command -v timeout >/dev/null 2>&1; then bounded=(timeout 1800); fi
  "${bounded[@]}" podman run --rm --pull=never --network=none --userns=keep-id --entrypoint=/bin/true "$AGENT_REF" >/dev/null 2>&1 \
    || warn "could not start the agent image once; the first task after the update may wait for it"
fi

# ---------------------------------------------------------------------------
# 4c. Let running work finish (#1688). The idle gate holds queued tasks and
#     waits for running steps and chat requests, at most DRAIN_MINUTES. The
#     update goes on in every case but an interrupt: a step still running then
#     is interrupted and continues after the restart. The NEW vornikctl drives
#     the gate, because the two ship together. On success the hold stays set
#     until the stop; the EXIT trap releases it when the update ends before that.
# ---------------------------------------------------------------------------
GATE="$REPO_DIR/scripts/deploy-idle-gate.sh"
if [[ "$DRAIN_MINUTES" != 0 && -x "$GATE" ]]; then
  log "Waiting up to $DRAIN_MINUTES minute(s) for running work to finish; queued tasks start after the update"
  gate_rc=0
  vornikctl_here "$GATE" --drain --rounds $((DRAIN_MINUTES * 4)) --task-rounds $((DRAIN_MINUTES * 4)) \
    --drain-rounds 20 --interval 15 --drain-ttl 600 || gate_rc=$?
  case "$gate_rc" in
    0) WORK_HELD=1 ;;
    3) warn "work still runs after $DRAIN_MINUTES minute(s); going on. Interrupted steps continue after the restart." ;;
    1|64) warn "could not wait for running work (the message above says why; a refused key must be an admin key); going on. Interrupted steps continue after the restart." ;;
    *) die "interrupted while waiting for running work — nothing swapped" ;;
  esac
fi

# ---------------------------------------------------------------------------
# 4d. Recreate the sidecar containers created from the images just rebuilt
#     (design §12, C5/C6). A rebuilt tag alters no existing container; the
#     scraper and broker sidecars would keep running the previous image with
#     nothing to report it — the agent pool drains at the cutover, they do
#     not. Before the cutover, because the daemon's MCP client to a recreated
#     broker reconnects only when the daemon restarts, which step 5 does; and
#     fatal, so a failure leaves old daemon + old containers + new images
#     (which image_freshness reports) rather than new daemon + old sidecars
#     (which nothing does). Recreating is not graceful: a tool call in
#     flight against that sidecar fails. So it comes after step 4c's wait.
# ---------------------------------------------------------------------------
if [[ "$REBUILD_IMAGES" == 1 && -s "$REBUILT_ROWS" ]]; then
  if [[ "$RECREATE_SIDECARS" == 1 ]]; then
    log "Recreating sidecar containers created from the rebuilt images"
    "$REPO_DIR/deployments/podman/recreate-sidecars.sh" < "$REBUILT_ROWS" \
      || die "sidecar recreate failed — nothing swapped; the daemon and its sidecars still run the previous release, and the rebuilt images wait (vornikctl doctor reports them)"
  else
    warn "--no-recreate-sidecars: containers created from the rebuilt images are NOT being recreated."
    warn "  They keep running the previous image until you recreate them; this is what would run:"
    "$REPO_DIR/deployments/podman/recreate-sidecars.sh" --dry-run < "$REBUILT_ROWS" || true
  fi
fi

# ---------------------------------------------------------------------------
# 5. Cutover: stop, install, start (migrations apply on boot; under Type=notify
#    the start waits for READY=1).
# ---------------------------------------------------------------------------
log "Stopping $SERVICE"
systemctl --user stop "$SERVICE"
WORK_HELD=0 # the daemon that held it is gone; the next one starts without a hold

# The database image (#1194; postgres image pin design §2.2), with the daemon
# stopped so nothing is connected while Postgres restarts. On a failure the
# old daemon starts again on the unchanged binaries, and the update stops.
if [[ "$DB_IMAGE" == 1 ]]; then
  if ! VORNIK_PG_CONTAINER="$PG_CONTAINER" VORNIK_PG_USER="$PG_USER" \
       "$REPO_DIR/deployments/podman/pg-image-step.sh" "$REPO_DIR/deployments/podman" "$BK"; then
    warn "the database image step failed (its messages above say what to do); starting the old $SERVICE again"
    systemctl --user start "$SERVICE" || warn "could not start $SERVICE; start it by hand"
    die "database image step failed; nothing else was changed"
  fi
else
  warn "--no-db-image: the database stays on its current image; vornikctl doctor reports a collation mismatch if one exists"
fi
log "Installing new binaries into $BIN_DIR"
install -m 0755 "$REPO_DIR/.bin/vornik"    "$BIN_DIR/vornik"
install -m 0755 "$REPO_DIR/.bin/vornikctl" "$BIN_DIR/vornikctl"

# Config assets the release added (design §15.5): new subtrees such as
# agent-templates never reached an updated install. Preserve-existing, except
# that a canonical file nobody edited follows the release (drift design slice
# H). With the service stopped, so the new daemon starts on these files: it
# reads agent-templates at start. One exception to "kept" (#776): an edited
# pricing.yaml gains the shipped model rows it lacks and changes no line it
# has; the merged file is installed only after the NEW vornikctl (VORNIK_CTL,
# just installed above) parses it the way the daemon will. A warning, not a
# failure: the binaries are already swapped.
CONFIG_ROOT="$(dirname "$CONFIG")"
log "Deploying config assets into $CONFIG_ROOT/configs (files you edited are kept; an edited pricing.yaml gains new shipped rows)"
if ! VORNIK_DEPLOY_REVISION="$(git -C "$REPO_DIR" rev-parse HEAD)" VORNIK_CTL="$BIN_DIR/vornikctl" \
     "$REPO_DIR/scripts/config-deploy.sh" "$CONFIG_ROOT"; then
  warn "config asset deploy reported a problem; re-run it by hand:"
  warn "  VORNIK_DEPLOY_REVISION=\$(git -C $REPO_DIR rev-parse HEAD) VORNIK_CTL=$BIN_DIR/vornikctl $REPO_DIR/scripts/config-deploy.sh $CONFIG_ROOT"
fi

# The rollback's checkout line names the INSTALLED commit (§15.1); with none
# known it prints how to find it, never a guess.
rollback_checkout() {
  local say="$1"
  if [[ "$INSTALLED_COMMIT" != unknown ]]; then
    "$say" "  git -C $REPO_DIR checkout $INSTALLED_COMMIT"
  else
    "$say" "  # the installed commit is unknown (version ${INSTALLED_VERSION:-absent}): run"
    "$say" "  # $BK/vornik.prev -version and check out the commit it names"
  fi
}

# A cutover that did not come up: the journal, the rollback, and the exit.
fail_cutover() {
  warn "$1. Recent logs:"
  journalctl --user -u "$SERVICE" -n 30 --no-pager || true
  echo
  warn "ROLLBACK:"
  warn "  systemctl --user stop $SERVICE"
  warn "  install -m0755 $BK/vornik.prev $BIN_DIR/vornik"
  warn "  install -m0755 $BK/vornikctl.prev $BIN_DIR/vornikctl"
  rollback_checkout warn
  warn "  systemctl --user start $SERVICE"
  die "$2"
}

# The bundled scraper (#1216; control-plane hub design, amendment 2026-12-21):
# an install whose target ships it and where it answers gets the daemon-wide
# entry, unless config.yaml already names a scraper. Projects still subscribe.
if [[ -f "$REPO_DIR/deployments/podman/scraper.compose.yaml" ]] \
   && "$BIN_DIR/vornikctl" config mcp-server-ensure --help >/dev/null 2>&1 \
   && curl -fsS -m 3 "http://127.0.0.1:${SCRAPER_PORT:-8787}/healthz" >/dev/null 2>&1; then
  # The token this install set for it, if any (#1711). The updater makes none.
  scraper_auth=()
  if grep -Eqs '^SCRAPER_AUTH_TOKEN=.' "$(dirname "$CONFIG")/secrets/scraper.env"; then scraper_auth=(--bearer-secret SCRAPER_AUTH_TOKEN); fi
  "$BIN_DIR/vornikctl" config mcp-server-ensure --config "$CONFIG" --name scraper --transport sse \
    --url "http://127.0.0.1:${SCRAPER_PORT:-8787}/sse" --timeout-seconds 90 ${scraper_auth[@]+"${scraper_auth[@]}"} \
    || warn "could not register the scraper in $CONFIG; vornikctl doctor names the entry to add"
fi

# Under Type=notify (#898) the start returns when the daemon sends READY=1, and
# fails when it exits first or TimeoutStartSec passes. An older quickstart
# installed a Type=simple unit, and the updater never rewrites a unit. Under
# Type=simple the start returns at once and a hung boot is never bounded, so
# say so.
unit_type="$(systemctl --user show -p Type --value "$SERVICE" 2>/dev/null || true)"
if [[ -n "$unit_type" && "$unit_type" != notify ]]; then
  warn "$SERVICE is Type=$unit_type: systemd reports it started before it serves, and never times out a hung boot (#898)."
  warn "  Set Type=notify in it, or install the shipped unit:"
  warn "  install -m 0644 $REPO_DIR/deployments/podman/systemd/vornik.service ~/.config/systemd/user/$SERVICE && systemctl --user daemon-reload"
fi
log "Starting $SERVICE (auto-applies additive migrations; waits for READY=1 under Type=notify)"
if ! systemctl --user start "$SERVICE"; then
  fail_cutover "$SERVICE did not start" "start failed"
fi

# ---------------------------------------------------------------------------
# 6. Verify
# ---------------------------------------------------------------------------
log "Waiting for readiness"
ready=0
for _ in $(seq 1 60); do
  if curl -fsS "$READYZ_URL" >/dev/null 2>&1; then ready=1; break; fi
  sleep 1
done
if [[ "$ready" != 1 ]]; then
  fail_cutover "Service did not report ready within 60s" "readiness check failed"
fi

# The upgrade succeeded. Say so in the backup's own record: a dump whose run
# never got here carries no stamp, and the pruner below keeps the newest such
# dump as the rollback point of a failed upgrade (#394, retention design
# §8.2.3).
echo "upgrade_completed_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)" >> "$BK/STATE.txt"

NEW_DBVER="$(pg 'SELECT max(version) FROM migrations;')"

# Scheduled backups (#1203): an install from before 2026.12.7 has no timer.
# The script never replaces an existing vornik-backup unit and never fails.
# The dependency timer (#1365) is installed the same way and stays off.
if [[ -x "$REPO_DIR/deployments/podman/install-timer.sh" ]]; then
  user_units="$HOME/.config/systemd/user" user_config="${VORNIK_CONFIG_DIR:-$HOME/.config/vornik}"
  "$REPO_DIR/deployments/podman/install-timer.sh" vornik-backup on "$user_units" "$user_config" "$BIN_DIR" || true
  "$REPO_DIR/deployments/podman/install-timer.sh" vornik-deps off "$user_units" "$user_config" "$BIN_DIR" || true
fi
echo
log "Upgrade complete."
echo "  /readyz : ready"
echo "  version : $("$BIN_DIR/vornikctl" version 2>&1 | sed -n 1p)"
echo "  DB migr : v${CURRENT_DBVER:-?} -> v${NEW_DBVER:-?}"
echo "  backup  : $BK"
echo
echo "Rollback if needed:"
echo "  systemctl --user stop $SERVICE"
echo "  install -m0755 $BK/vornik.prev $BIN_DIR/vornik"
echo "  install -m0755 $BK/vornikctl.prev $BIN_DIR/vornikctl"
rollback_checkout echo
echo "  systemctl --user start $SERVICE"
echo "  # full DB restore (only if a migration ever misbehaves):"
echo "  #   podman exec -i $PG_CONTAINER pg_restore -U $PG_USER -d $PG_DB --clean < $BK/$DUMP"
echo "  # (this dump is kept for retention.upgrade_dump_grace_days, default 14,"
echo "  #  after today; the binaries above are kept)"

# Step 6's doctor (#415 item 1, 2026-10-17). The header and UPDATING.md said
# this step runs doctor; until now nothing did. It runs the INSTALLED
# vornikctl against the daemon that just reported ready, so its findings are
# the new release's view of this install. Warning only: the cutover has
# happened and readiness passed, so a finding is something to look at, never a
# reason to report the upgrade as failed (and the operator may have checks
# that warn by design, such as a pinned image). Bounded, because a doctor that
# hangs must not hold the update open; image-freshness design §21.
echo
log "Running vornikctl doctor against the upgraded daemon (bounded at 300 s; warnings do not fail the update)"
doctor_cmd=("$BIN_DIR/vornikctl" doctor)
if command -v timeout >/dev/null 2>&1; then
  doctor_cmd=(timeout 300 "${doctor_cmd[@]}")
fi
if vornikctl_here "${doctor_cmd[@]}"; then
  log "doctor: no findings"
else
  doctor_rc=$?
  warn "doctor reported findings or could not finish (exit $doctor_rc); the upgrade itself succeeded."
  warn "  re-run: $BIN_DIR/vornikctl doctor"
fi

# ---------------------------------------------------------------------------
# 7. Prune older database dumps (#394). Each dump is a full copy of the
#    database, so an erasure made after it is undone in it. The policy (keep
#    the newest retention.upgrade_dump_keep, default 2; remove one
#    retention.upgrade_dump_grace_days, default 14, after its upgrade) lives in
#    ONE place, the vornikctl just installed; this script only calls it, on the
#    directory it writes backups to. A failure here is a warning: the upgrade
#    has already succeeded. Design: 2026-10-12-tool-audit-retention-floor §8.2.3.
# ---------------------------------------------------------------------------
echo
log "Pruning older upgrade database dumps"
if ! "$BIN_DIR/vornikctl" retention upgrade-dumps --dir "$HOME" --apply; then
  warn "pruning older upgrade dumps failed; the upgrade itself succeeded. Re-run by hand:"
  warn "  $BIN_DIR/vornikctl retention upgrade-dumps --dir $HOME --apply"
fi
