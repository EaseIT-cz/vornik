#!/usr/bin/env bash
# GitHub #1072: run-gate.sh opened the gate lock on fd 9 and every child
# inherited it, so a process that outlived the gate (an orphaned e2e agent
# container's conmon/crun, 2026-12-10) held the lock and refused every later
# gate. The runner must hold the lock while the gate runs, and leave it free
# when it exits, whatever its children leave behind. Removing leftover e2e
# containers (#1144) is checked against a stub podman.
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
cat "\${CONTAINERS_CONF_OVERRIDE:-/dev/null}" > \$TMPDIR/conf-seen
# The stub runs with fd 9 closed, so a fresh flock on the same file fails only
# while the runner itself still holds the lock: "held" means the runner does.
if flock -n "$G/gate.lock" true 2>/dev/null; then echo free; else echo held; fi > \$TMPDIR/lock-during
STUB
git add -A && git -c user.name=t -c user.email=t@example.invalid commit -qm stub
git push -q "$G/repo.git" HEAD:main HEAD:gate
SHA=$(git rev-parse HEAD)
git clone -q "$G/repo.git" "$G/wt"
PW=pw-$$-not-in-any-argument
echo "$PW" > "$G/pg-password"
REAL_ENV=$(command -v env)
printf '#!/bin/sh\nprintf "%%s\\n" "$@" >> "%s"\nexec "%s" "$@"\n' "$T/env-argv" "$REAL_ENV" > "$T/bin/env"
chmod +x "$T/bin/env"

# A stub podman (#1144): id | annotation | age in seconds | state. rm of
# "stuck" fails. Every rm is recorded.
cat > "$T/containers" <<'LIST'
oldexited|abc1234|20000|exited
oldcreated|abc1234|20000|created
stuck|abc1234|20000|created
youngcreated|abc1234|30|created
oldrunning|abc1234|20000|running
hermes||20000|exited
gone|abc1234|20000|exited
LIST
cat > "$T/bin/podman" <<STUB
#!/usr/bin/env bash
case "\$1" in
info) [ ! -e "$T/old-podman" ] ;;
ps) # As podman: every container unless the status filters are given.
    case "\$*" in *"--filter status=exited --filter status=created"*) f=1 ;; *) f= ;; esac
    awk -F'|' -v f="\$f" '!f || \$4!="running"{print \$1}' "$T/containers" ;;
inspect) [ "\$2" != gone ] || exit 125
    awk -F'|' -v id="\$2" -v now="\$(date +%s)" '\$1==id{print \$2"|"now-\$3"|"\$4}' "$T/containers" ;;
rm) echo "\$*" >> "$T/removed"; case "\$*" in *stuck*|"rm oldrunning") exit 2 ;; esac ;;
esac
STUB
chmod +x "$T/bin/podman"

cd "$T" || exit 1
PATH="$T/bin:$PATH" GATE_HOME="$G" bash "$HERE/ci-vm-run-gate.sh" "$SHA" >"$T/out" 2>&1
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
check "the gate sees the database password" test "$(cat "$G/tmp/pw-seen")" = "$PW"
# Observed, not read from the source (GitHub #1176 D4-F8): the env in PATH
# records its arguments, which hold the gate's whole start command.
check "the argument recorder saw the gate start" grep -q "gate-stamp.sh run" "$T/env-argv"
# shellcheck disable=SC2016 # the child shell expands $1
check "no argument carries the password" bash -c '! grep -qF "$1" "$2"' _ "$PW" "$T/env-argv"
check "XDG_RUNTIME_DIR is the running user's" test "$(cat "$G/tmp/xdg-seen")" = "/run/user/$(id -u)"
# shellcheck disable=SC2016 # the child shell expands $1
check "no hard-coded runtime uid (this host's uid may be the same one)" bash -c '! grep -v "^[[:space:]]*#" "$1" | grep -q "/run/user/[0-9]"' _ "$HERE/ci-vm-run-gate.sh"

# GitHub #1144: containers a finished gate left behind.
check "every podman call of the gate gets the run annotation" grep -qF "vornik.gate.run=$SHA" "$G/tmp/conf-seen"
check "only old, stopped containers of a gate are removed, never by force" test "$(tr '\n' ' ' < "$T/removed")" = "rm oldexited rm oldcreated rm stuck "
check "a removal is logged" grep -q "reap: removed oldexited (exited, gate abc1234" "$G/gate-$SHA.log"
check "a failed removal is logged" grep -q "reap: could not remove stuck" "$G/gate-$SHA.log"
check "the log says how many were examined" grep -q "reap: 2 removed of 6 stopped" "$G/gate-$SHA.log"
check "a container that cannot be read is logged" grep -q "reap: could not read gone" "$G/gate-$SHA.log"
# A podman that hangs must not hold the lock (review eec5).
# shellcheck disable=SC2016 # the child shell expands $1
check "every podman call of the runner has a time limit" bash -c '! grep -v "^[[:space:]]*#" "$1" | grep -E "podman (ps|inspect|rm|info)" | grep -vq "timeout [0-9]* podman"' _ "$HERE/ci-vm-run-gate.sh"
# A podman that refuses the setting must not break the gate.
touch "$T/old-podman"
PATH="$T/bin:$PATH" GATE_HOME="$G" bash "$HERE/ci-vm-run-gate.sh" "$SHA" >"$T/out3" 2>&1
check "a podman that refuses the setting still runs the gate" grep -q "gate exit 0" "$G/gate-$SHA.log"
check "without the setting" test ! -s "$G/tmp/conf-seen"
check "and the log says so" grep -q "podman refuses the annotation setting" "$G/gate-$SHA.log"
rm "$T/old-podman"

# The install step: refused while a gate runs, atomic otherwise.
exec 8>"$G/gate.lock"; flock -n 8
GATE_HOME="$G" bash "$HERE/ci-vm-install-gate.sh" >"$T/inst" 2>&1; rc=$?
flock -u 8; exec 8>&-
check "installing while a gate runs is refused with 75" test "$rc" -eq 75
check "and writes nothing" test ! -e "$G/run-gate.sh"
GATE_HOME="$G" bash "$HERE/ci-vm-install-gate.sh" >"$T/inst" 2>&1
check "installing copies the runner" cmp -s "$HERE/ci-vm-run-gate.sh" "$G/run-gate.sh"
check "the installed runner is executable" test -x "$G/run-gate.sh"

echo "ci-vm-run-gate_test: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
