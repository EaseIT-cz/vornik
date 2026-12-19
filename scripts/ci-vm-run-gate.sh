#!/usr/bin/env bash
# The seven-lane gate (scripts/gate-stamp.sh run) on the CI VM, for commits
# pushed from the lead host into repo.git branch gate (2026-11-21: the #809
# study holds the lead host, so gates run here). Usage: run-gate.sh <sha>
set -u
umask 022   # a login shell (su - e2e) sets 002; tests refuse a group-writable private dir
SHA=${1:?sha}
G=${GATE_HOME:-/home/e2e/gate}   # GATE_HOME: test seam (#1072)
# One gate at a time (2026-11-27): two gates in the one worktree switched
# each other's checkout and temp files mid-run. A second start exits 75.
#
# Only this shell holds the lock (#1072, 2026-12-10). The gate's work runs in
# gate() with fd 9 closed (`gate 9>&-`), so no process it starts, however
# long it lives (an e2e agent container stuck in `crun create`), inherits the
# lock and refuses every later gate.
exec 9>"$G/gate.lock"
flock -n 9 || { echo "run-gate: another gate holds $G/gate.lock; refusing" >&2; exit 75; }

# gate() runs in this shell, so fd 9 is closed by its one call site,
# `gate 9>&-`, not by the function. Call it only that way.
gate() {
  cd "$G/wt" || { echo "run-gate: cd $G/wt failed" >> "$G/gate-$SHA.log"; return 2; }
  git fetch -q --tags origin main gate || { echo "run-gate: git fetch failed" >> "$G/gate-$SHA.log"; return 2; }   # main: lint-strict diffs against origin/main; tags: the EULA pins
  git checkout -q -f --detach "$SHA" || { echo "run-gate: checkout of $SHA failed" >> "$G/gate-$SHA.log"; return 2; }
  [ -z "$(git status --porcelain)" ] || { echo "run-gate: dirty worktree" | tee -a "$G/gate-$SHA.log"; return 2; }
  # The password is read by the child shell, never put on an argument list:
  # argv is readable in /proc by every process on the host (GitHub #1150
  # F2-F1). XDG_RUNTIME_DIR is the running user's (F2-F3).
  # shellcheck disable=SC2016 # the child shell expands $1, not this one
  env -i HOME=/home/e2e USER=e2e LOGNAME=e2e LANG=C.UTF-8 \
    PATH=/home/e2e/go/bin:/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin \
    XDG_RUNTIME_DIR="/run/user/$(id -u)" GOTOOLCHAIN=go1.26.11 \
    TMPDIR="$G/tmp" GOTMPDIR="$G/tmp" GATE_STAMP_DIR="$G/stamps" \
    POSTGRES_HOST=127.0.0.1 POSTGRES_PORT=55432 POSTGRES_USER=vornik_it \
    CE_PARITY_SKIP=1 bash -c 'POSTGRES_PASSWORD="$(cat "$1")" && export POSTGRES_PASSWORD && exec bash scripts/gate-stamp.sh run' _ "$G/pg-password" \
    > "$G/gate-$SHA.log" 2>&1
}
gate 9>&-
rc=$?
echo "gate exit $rc" >> "$G/gate-$SHA.log"
exit $rc
