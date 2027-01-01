#!/usr/bin/env bash
# Tests for recreate-sidecars.sh (image-freshness design §12.4 test 1).
#
# Stubs podman and systemctl on PATH and records what the script asked them
# to do, so the recreate rule per container kind can be asserted without a
# container runtime: a compose-labelled container yields ONE
# `compose -f <file> up -d --no-deps --force-recreate <service>` against the
# labelled file (with --env-file when one is configured), a unit-run
# container yields ONE `systemctl --user restart <unit>`, a tag with no
# containers yields nothing, health-on-failure is carried over, --dry-run
# runs nothing, and a failing recreate exits non-zero naming the tag.
#
# Run: bash deployments/podman/recreate_sidecars_test.sh
set -u
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="$SCRIPT_DIR/recreate-sidecars.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
CALLS="$TMP/calls"
: > "$CALLS"

# The stubbed host: two broker containers from one compose stack, one
# unit-run scraper, one agent container that is nobody's sidecar.
cat > "$TMP/bin/podman" <<'EOF'
#!/usr/bin/env bash
echo "podman $*" >> "$CALLS"
# A container's id changes when something recreates it; KEEP_OLD=1 is the host
# where "up" starts the old container again and exits 0 (GitHub #1572).
case "$*" in *"{{.Id}}"*) cat "$GEN"; exit 0 ;; esac
case "$1 $2" in
  "ps -a")
    if [ "${NO_CONTAINERS:-0}" = 1 ]; then exit 0; fi
    [ "$*" = "ps -a --format json" ] || exit 125 # what every podman answers alike
    stack='"com.docker.compose.project.config_files":"deployments/podman/trading.compose.yaml","com.docker.compose.project.working_dir":"/repo/deployments/podman"'
    cat <<JSON
[{"Names":["vornik-broker-ta"],"Image":"localhost/vornik-broker-ta:latest","Labels":{$stack,"com.docker.compose.service":"broker-ta"}},
 {"Names":["vornik-broker-news"],"Image":"localhost/vornik-broker-news:latest","Labels":{$stack,"com.docker.compose.service":"broker-news","vornik.managed":"true"}},
 {"Names":["vornik-scraper"],"Image":"localhost/vornik-scraper:latest","Labels":null},
 {"Names":["vornik-snake-lead-task-1"],"Image":"ghcr.io/easeit-cz/vornik-agent:latest","Labels":{"vornik.managed":"true"}}]
JSON
    ;;
  "inspect vornik-broker-ta") echo "restart" ;;
  "inspect vornik-broker-news") echo "none" ;;
  "inspect "*) echo "" ;;
  "compose "*) echo "compose-saw-key=${VORNIK_BROKER_DAEMON_API_KEY:-<unset>}" >> "$CALLS"
               if [ "${FAIL_COMPOSE:-0}" = 1 ]; then exit 7; fi
               if [ "${KEEP_OLD:-0}" != 1 ]; then echo x >> "$GEN"; fi ;;
  "update "*) ;;
esac
exit 0
EOF
cat > "$TMP/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
echo "systemctl $*" >> "$CALLS"
if [ "${KEEP_OLD:-0}" != 1 ]; then echo x >> "$GEN"; fi
exit 0
EOF
chmod +x "$TMP/bin/podman" "$TMP/bin/systemctl"
GEN="$TMP/generation"; echo x > "$GEN"
export PATH="$TMP/bin:$PATH" CALLS GEN VORNIK_RECREATE_WAIT=1

pass=0; fail=0
ok()  { pass=$((pass+1)); echo "PASS: $1"; }
bad() { fail=$((fail+1)); echo "FAIL: $1"; }
# expect <ok-message> <bad-message> <command...>: PASS when the command
# succeeds, FAIL (with the recorded calls) otherwise.
expect() {
  local okmsg="$1" badmsg="$2"; shift 2
  if "$@"; then ok "$okmsg"; else bad "$badmsg: $(tr '\n' ' ' < "$CALLS")"; fi
}
# expect_not <ok-message> <bad-message> <command...>: the inverse.
expect_not() {
  local okmsg="$1" badmsg="$2"; shift 2
  if "$@"; then bad "$badmsg: $(tr '\n' ' ' < "$CALLS")"; else ok "$okmsg"; fi
}
# The emitter's rows for three rebuilt tags; "-" is NoTarget (design §12 C8).
rows() {
  printf 'localhost/vornik-broker-ta:latest\tservices/broker-ta/Containerfile\t-\t.\tcompose:trading\n'
  printf 'localhost/vornik-scraper:latest\tservices/scraper/Containerfile\t-\t.\tunit:vornik-scraper|compose:scraper\n'
  printf 'localhost/vornik-scraper-login:latest\timages/vornik-scraper-login/Containerfile\t-\t.\tunit:vornik-scraper|compose:scraper\n'
}

# --- 1. one compose recreate per labelled container, against the labelled file, with the env file
: > "$CALLS"; touch "$TMP/trading.env"
out=$(rows | VORNIK_TRADING_ENV="$TMP/trading.env" bash "$SCRIPT" 2>&1); rc=$?
expect "exit 0 on a clean run" "exit $rc" test "$rc" -eq 0
# The label names the file relative to where compose was RUN (the repo root),
# and working_dir is the file's own directory: the script must resolve by
# basename against working_dir, not join the two (which doubled the path on
# the reference host's first dry run).
expect "broker-ta recreated through its compose file (resolved by basename against working_dir) with --no-deps --force-recreate and the env file" \
  "no compose recreate for broker-ta against /repo/deployments/podman/trading.compose.yaml" \
  grep -q -- "podman compose -f /repo/deployments/podman/trading.compose.yaml --env-file $TMP/trading.env up -d --no-deps --force-recreate broker-ta" "$CALLS"
n=$(grep -c "force-recreate broker-ta" "$CALLS")
expect "exactly one recreate for broker-ta" "broker-ta recreated $n times" test "$n" = 1
expect_not "a container whose tag was not rebuilt is left alone" "broker-news was not in the rebuilt rows and must not be recreated" grep -q "force-recreate broker-news" "$CALLS"
expect_not "agent containers are ignored" "the agent container is nobody's sidecar" grep -q "vornik-snake-lead-task-1" "$CALLS"

# --- 2. health-on-failure carried over from the old container
expect "health-on-failure=restart re-applied to the recreated broker-ta" "health-on-failure not re-applied" grep -q "podman update --health-on-failure=restart vornik-broker-ta" "$CALLS"

# --- 3. a unit-run container restarts its unit, named by the condition
expect "the scraper's unit is restarted (the unit's ExecStartPre rm -f makes it a recreate)" "no unit restart for the scraper" grep -q "systemctl --user restart vornik-scraper" "$CALLS"
expect_not "the scraper is not handed to compose" "a unit-run container must not be handed to compose" grep -q "force-recreate.*scraper" "$CALLS"

# --- 4. a rebuilt tag with no containers is a no-op that says so
if echo "$out" | grep -q "vornik-scraper-login:latest.*no container"; then ok "a tag with no containers is reported, not an error"; else bad "missing no-container line: $out"; fi

# --- 5. --dry-run runs nothing
: > "$CALLS"
out=$(rows | bash "$SCRIPT" --dry-run 2>&1); rc=$?
expect "--dry-run exits 0" "--dry-run exit $rc" test "$rc" -eq 0
expect_not "--dry-run recreated nothing" "--dry-run must not recreate anything" grep -q -E "podman compose |systemctl --user restart|podman update" "$CALLS"
if echo "$out" | grep -q "would recreate vornik-broker-ta"; then ok "--dry-run names what it would recreate"; else bad "--dry-run output: $out"; fi

# --- 6. a failing recreate is fatal and names the tag
: > "$CALLS"
out=$(rows | FAIL_COMPOSE=1 bash "$SCRIPT" 2>&1); rc=$?
expect "a failed recreate exits non-zero" "a failed recreate must not exit 0" test "$rc" -ne 0
if echo "$out" | grep -q "localhost/vornik-broker-ta:latest"; then ok "the failure names the tag"; else bad "failure output lacks the tag: $out"; fi

# --- 7. the env file beats a stale export (GitHub #515; image-freshness §22).
#        Incident 2026-10-01: broker-mcp recreated from a shell still exporting
#        the rotated-out daemon key; compose interpolation preferred the export.
: > "$CALLS"; printf 'VORNIK_BROKER_DAEMON_API_KEY=sk-from-the-file\n' > "$TMP/trading.env"
out=$(rows | VORNIK_BROKER_DAEMON_API_KEY=sk-stale-export VORNIK_TRADING_ENV="$TMP/trading.env" bash "$SCRIPT" 2>&1)
expect "compose sees the env file's key, not the stale export" "compose saw: $(grep compose-saw-key "$CALLS")" \
  grep -q "compose-saw-key=sk-from-the-file" "$CALLS"
expect "the logged compose call is unchanged" "compose args changed" \
  grep -q -- "podman compose -f /repo/deployments/podman/trading.compose.yaml --env-file $TMP/trading.env up -d --no-deps --force-recreate broker-ta" "$CALLS"

# --- 8. a recreate that leaves the old container is a failure (GitHub #1572).
#        Measured 2026-12-27: podman-compose 1.6.0 prints "name already in use",
#        starts the old container and exits 0, so the old image kept running
#        under "container(s) recreated".
: > "$CALLS"
out=$(rows | KEEP_OLD=1 bash "$SCRIPT" 2>&1); rc=$?
expect "a container that was not replaced fails the run" "exit $rc with the old containers still there: $out" test "$rc" -ne 0
if echo "$out" | grep -q "vornik-broker-ta is still the old container"; then ok "the compose container is named"; else bad "not named: $out"; fi
if echo "$out" | grep -q "vornik-scraper is still the old container"; then ok "the unit's container is named"; else bad "not named: $out"; fi

# --- 9. a rebuilt agent image leaves the containers of running tasks alone
#        (GitHub #1688). Incident 2026-12-30: with three tasks running, the
#        update stopped with "3 of 3 container(s) could not be recreated".
: > "$CALLS"
agent_row='ghcr.io/easeit-cz/vornik-agent:latest\timages/vornik-agent/Containerfile\t-\t.\talways\n'
# shellcheck disable=SC2059 # the row is the format
out=$(printf "$agent_row" | bash "$SCRIPT" 2>&1); rc=$?
expect "a running task's container does not fail the update" "exit $rc: $out" test "$rc" -eq 0
if echo "$out" | grep -q "vornik-snake-lead-task-1 .* is the daemon's own"; then ok "the task's container is named as left alone"; else bad "not named: $out"; fi
expect_not "nothing is recreated for it" "something was recreated" grep -q -E "podman compose |systemctl --user restart" "$CALLS"

# --- 10. a host without containers is a no-op, also when podman prints nothing
out=$(rows | NO_CONTAINERS=1 bash "$SCRIPT" 2>&1); rc=$?
expect "a host without containers does not fail the update" "exit $rc: $out" test "$rc" -eq 0

echo "recreate-sidecars: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
