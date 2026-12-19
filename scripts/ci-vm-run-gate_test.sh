#!/usr/bin/env bash
# GitHub #1072: run-gate.sh opened the gate lock on fd 9 and every child
# inherited it, so a process that outlived the gate (an orphaned e2e agent
# container's conmon/crun, 2026-12-10) held the lock and refused every later
# gate. The runner must hold the lock while the gate runs, and leave it free
# when it exits, whatever its children leave behind. Removing leftover e2e
# containers is out of scope here: #1144 (a label-and-age reaper).
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d); trap '[ -s "$T/gate/tmp/child.pid" ] && kill "$(cat "$T/gate/tmp/child.pid")" 2>/dev/null; rm -rf "$T"' EXIT
pass=0; fail=0
check() { local d=$1; shift; if "$@"; then echo "  ok   $d"; pass=$((pass+1)); else echo "  FAIL $d"; fail=$((fail+1)); fi; }

# A gate home: an origin with main and gate branches, a worktree, and a
# stub gate-stamp.sh that leaves a background child running after it exits.
G=$T/gate; mkdir -p "$G/tmp" "$G/stamps" "$T/bin"
git init -q --bare "$G/repo.git"
git init -q "$T/src" && cd "$T/src" || exit 1
mkdir scripts && cat > scripts/gate-stamp.sh <<STUB
#!/usr/bin/env bash
setsid sleep 600 >/dev/null 2>&1 &   # outlives the gate, like a stuck crun
echo \$! > \$TMPDIR/child.pid
echo stub-gate-ran
printf "%s" "\${POSTGRES_PASSWORD:-}" > \$TMPDIR/pw-seen
printf "%s" "\${XDG_RUNTIME_DIR:-}" > \$TMPDIR/xdg-seen
# The stub runs with fd 9 closed, so a fresh flock on the same file fails only
# while the runner itself still holds the lock: "held" means the runner does.
if flock -n "$G/gate.lock" true 2>/dev/null; then echo free; else echo held; fi > \$TMPDIR/lock-during
STUB
git add -A && git -c user.name=t -c user.email=t@example.invalid commit -qm stub
git push -q "$G/repo.git" HEAD:main HEAD:gate
SHA=$(git rev-parse HEAD)
git clone -q "$G/repo.git" "$G/wt"
echo x > "$G/pg-password"

cd "$T" || exit 1
GATE_HOME="$G" bash "$HERE/ci-vm-run-gate.sh" "$SHA" >"$T/out" 2>&1
check "the gate ran" grep -q "gate exit 0" "$G/gate-$SHA.log"
check "the runner held the lock while the gate ran" grep -qx held "$G/tmp/lock-during"
check "a child that outlives the gate does not hold the lock" flock -n "$G/gate.lock" true
# A second gate while the first holds the lock still refuses (exit 75).
exec 8>"$G/gate.lock"; flock -n 8
GATE_HOME="$G" bash "$HERE/ci-vm-run-gate.sh" "$SHA" >"$T/out2" 2>&1; rc=$?
flock -u 8; exec 8>&-
check "a second gate while one runs is refused with 75" test "$rc" -eq 75
check "the refusal names the lock (not another exit 75)" grep -q "another gate holds" "$T/out2"

# GitHub #1150 F2-F1: the password reaches the gate but is never an
# argument (argv is readable in /proc by every process on the host); F2-F3:
# XDG_RUNTIME_DIR is the running user's, not a hard-coded uid.
check "the gate sees the database password" test "$(cat "$G/tmp/pw-seen")" = x
# The parent shell must not expand the password file into env's arguments.
# shellcheck disable=SC2016 # the child shell expands $1
check "no argument list carries the password" bash -c '! grep -qF "POSTGRES_PASSWORD=\"\$(cat \"\$G/pg-password" "$1"' _ "$HERE/ci-vm-run-gate.sh"
check "XDG_RUNTIME_DIR is the running user's" test "$(cat "$G/tmp/xdg-seen")" = "/run/user/$(id -u)"
# shellcheck disable=SC2016 # the child shell expands $1
check "no hard-coded runtime uid (this host's uid may be the same one)" bash -c '! grep -q "/run/user/[0-9]" "$1"' _ "$HERE/ci-vm-run-gate.sh"

echo "ci-vm-run-gate_test: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
