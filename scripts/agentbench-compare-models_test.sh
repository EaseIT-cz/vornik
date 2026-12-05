#!/usr/bin/env bash
# shellcheck disable=SC2015 # ok/bad always return 0
# Tests for scripts/agentbench-reproduce.sh --compare-models (GitHub #1000,
# public agent benchmark design §7.5): the order of the steps around each arm,
# with vornikctl and the per-arm run replaced by recording stubs.
#
# Run: bash scripts/agentbench-compare-models_test.sh
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="$HERE/agentbench-reproduce.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
pass=0
fail=0
ok() { echo "PASS: $1"; pass=$((pass + 1)); }
bad() { echo "FAIL: $1"; fail=$((fail + 1)); }

LOG="$TMP/calls.log"
mkdir -p "$TMP/cfg/configs/swarms"
printf -- '---\nswarmId: dev-swarm\n---\n' > "$TMP/cfg/configs/swarms/dev-swarm.md"
printf '[]' > "$TMP/tasks.json"

cat > "$TMP/vornikctl" <<EOF
#!/usr/bin/env bash
echo "vornikctl \$*" >> "$LOG"
case "\$*" in
  "bench agent --help") exit 0 ;;
  *"probe-model"*"--model bad"*) echo "not served" >&2; exit 1 ;;
  *"probe-model"*) exit 0 ;;
  *"comparison-preregistration"*) out="\${@: -1}"; echo '{}' > "\$out" ;;
  *"pin-swarm"*)
    # Like the real verb: pinning keeps the original, --restore removes it.
    keep=""; prev=""
    for a in "\$@"; do [ "\$prev" = "--keep" ] && keep="\$a"; prev="\$a"; done
    case "\$*" in *--restore*) rm -f "\$keep" ;; *) touch "\$keep"; echo "abc123" ;; esac ;;
  "config reload") exit 0 ;;
  "config reload-status --json") echo '{"has_errors":false,"blocked":false}' ;;
  *"bench agent compare"*) echo "compared" ;;
esac
EOF
cat > "$TMP/arm" <<EOF
#!/usr/bin/env bash
echo "ARM \$*" >> "$LOG"
EOF
chmod +x "$TMP/vornikctl" "$TMP/arm"

run() { # extra args...
  : > "$LOG"
  env -i PATH="$PATH" HOME="$TMP" VORNIK_URL=http://127.0.0.1:8090 VORNIK_COMPANION_TOKEN=t \
    VORNIK_BENCH_DSN=dsn VORNIK_CTL="$TMP/vornikctl" VORNIK_BENCH_MODEL_ENDPOINT=http://e/v1 \
    AGENTBENCH_ARM_RUNNER="$TMP/arm" \
    bash "$SCRIPT" --tasks "$TMP/tasks.json" --daemon-config "$TMP/cfg/config.yaml" \
    --repeats 2 --out "$TMP/out" "$@" > "$TMP/out.txt" 2>&1
}

# 1. The order: both models probed first, then per arm pin, reload, check,
#    probe, run with --expect-model, restore; compare last.
run --compare-models m-a m-b
rc=$?
[ "$rc" = 0 ] && ok "compare mode exits 0" || bad "compare mode exited $rc: $(cat "$TMP/out.txt")"
seq=$(sed -E 's/^vornikctl bench agent (probe-model|pin-swarm|comparison-preregistration|compare).*--model ([^ ]+).*/\1 \2/; s/^vornikctl bench agent pin-swarm .*--restore.*/restore/; s/^vornikctl bench agent comparison-preregistration.*/prereg/; s/^vornikctl bench agent compare .*/compare/; s/^vornikctl config reload-status.*/status/; s/^vornikctl config reload$/reload/; s/^ARM .*--arm ([^ ]+).*--expect-model ([^ ]+) --pinned-swarm-sha256 ([^ ]+).*/arm \1 \2 \3/' "$LOG" | grep -v '^vornikctl bench agent --help' | tr '\n' ',')
want="probe-model m-a,probe-model m-b,prereg,pin-swarm m-a,reload,status,probe-model m-a,arm cmp-m-a m-a abc123,restore,reload,status,pin-swarm m-b,reload,status,probe-model m-b,arm cmp-m-b m-b abc123,restore,reload,status,compare,"
[ "$seq" = "$want" ] && ok "the steps run in order" || bad "order: got $seq want $want"
grep -q "^ARM .*--out $TMP/out/cmp-m-a" "$LOG" && ok "each arm writes its own directory" || bad "arm directory: $(grep ^ARM "$LOG")"
if grep -q -- "--compare-models" <(grep ^ARM "$LOG"); then bad "the arms must not see --compare-models"; else ok "the arms do not see --compare-models"; fi
grep -q "^ARM .*--repeats 2" "$LOG" && ok "other options pass through" || bad "pass-through: $(grep ^ARM "$LOG")"
grep -q "compare $TMP/out/cmp-m-a $TMP/out/cmp-m-b" "$LOG" && ok "compare reads the two arm directories" || bad "compare args"

# 1b. GitHub #1004 finding 14: --role-max-tokens raises the caps in both pins
#     and reaches both arms, so the two arms keep identical caps.
run --compare-models m-a m-b --role-max-tokens 8192
[ "$(grep -c "pin-swarm .*--model m-[ab] --min-role-max-tokens 8192" "$LOG")" = 2 ] \
  && ok "both pins raise the caps to the floor" || bad "pins: $(grep pin-swarm "$LOG")"
[ "$(grep -c "^ARM .*--role-max-tokens 8192" "$LOG")" = 2 ] \
  && ok "both arms receive the floor" || bad "arms: $(grep ^ARM "$LOG")"

# 2. The same model twice is refused before anything runs.
run --compare-models m-a m-a
if grep -q "pin-swarm\|^ARM" "$LOG"; then bad "equal models ran something"; else ok "equal models are refused before any step"; fi

# 3. A model the endpoint does not serve fails before any pin.
run --compare-models m-a bad
if grep -q "pin-swarm\|^ARM" "$LOG"; then bad "an unserved model pinned or ran"; else ok "an unserved model fails before any pin"; fi

# 4. Review 31e9 F1: without --out a re-run would start over, so it is refused.
: > "$LOG"
env -i PATH="$PATH" HOME="$TMP" VORNIK_URL=http://127.0.0.1:8090 VORNIK_COMPANION_TOKEN=t \
  VORNIK_BENCH_DSN=dsn VORNIK_CTL="$TMP/vornikctl" VORNIK_BENCH_MODEL_ENDPOINT=http://e/v1 \
  AGENTBENCH_ARM_RUNNER="$TMP/arm" \
  bash "$SCRIPT" --tasks "$TMP/tasks.json" --daemon-config "$TMP/cfg/config.yaml" \
  --compare-models m-a m-b > "$TMP/out.txt" 2>&1
rc=$?
if [ "$rc" -ne 0 ] && grep -q -- "needs --out" "$TMP/out.txt" && ! grep -q "probe-model" "$LOG"; then
  ok "no --out is refused before any step"
else
  bad "no --out: $(cat "$TMP/out.txt")"
fi

# 5. Review 31e9 F7: one model id is refused with the intended message.
out=$(env -i PATH="$PATH" HOME="$TMP" bash "$SCRIPT" --compare-models m-a 2>&1)
grep -q "needs two model ids" <<<"$out" && ok "one model id is refused" || bad "one model id: $out"

echo "agentbench-compare-models: $pass passed, $fail failed"
[ "$fail" = 0 ]
