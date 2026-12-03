#!/usr/bin/env bash
# Tests for scripts/agentbench-v3-measured-set.py (benchmark design §12.45.1
# rule 5, GitHub #955).
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TOOL="$HERE/agentbench-v3-measured-set.py"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
pass=0
fail=0
ok() { echo "PASS: $1"; pass=$((pass + 1)); }
bad() { echo "FAIL: $1"; fail=$((fail + 1)); }

printf '%s' '[{"id":"all-pass"},{"id":"none-finish"},{"id":"finish-fail"},{"id":"mixed"},{"id":"unfinished-pass"}]' > "$TMP/cal.json"
mkdir -p "$TMP/j"
python3 - "$TMP/j" <<'PY'
import json, sys
runs = {
    "all-pass": [(True, "passed")] * 3,
    "none-finish": [(False, "failed")] * 3,
    "finish-fail": [(True, "failed")] * 3,        # stays: finishes, never passes
    "mixed": [(True, "passed"), (False, "failed"), (True, "failed")],
    "unfinished-pass": [(False, "passed")] * 3,   # stays: a checkpoint that left passing code
}
for i, (tid, rs) in enumerate(runs.items()):
    tr = [{"taskId": tid, "repeat": n + 1, "succeeded": s, "acceptance": {"outcome": o}} for n, (s, o) in enumerate(rs)]
    json.dump({"manifest": {}, "records": [], "taskRuns": tr}, open(f"{sys.argv[1]}/cal-c0-taskbatch-{i}.json", "w"))
PY
if out=$(python3 -I "$TOOL" --calibrate "$TMP/cal.json" --journals "$TMP/j" --out "$TMP/m.json"); then ok "the tool runs"; else bad "the tool failed"; fi
got=$(python3 -c 'import json,sys; print(" ".join(t["id"] for t in json.load(open(sys.argv[1]))))' "$TMP/m.json" 2>/dev/null)
if [ "$got" = "finish-fail mixed unfinished-pass" ]; then ok "only the two uninformative cases leave"; else bad "measured set: $got"; fi
case "$out" in *"examined 5; removed 1 (every run finished and passed) and 1 (no run finished or passed); measured 3"*) ok "the denominator is printed" ;; *) bad "output: $out" ;; esac

# The harness writes each batch's input beside its journal
# (c0-taskbatch-N-tasks.json, a list of task definitions); the run directory
# of 2026-11-29 holds 654 of them. They are not journals and must be skipped,
# not crash the tool (found reading the calibration on 2026-12-01).
printf '%s' '[{"id":"all-pass","workflow":"dev-pipeline"}]' > "$TMP/j/c0-taskbatch-0-tasks.json"
if out=$(python3 -I "$TOOL" --calibrate "$TMP/cal.json" --journals "$TMP/j" --out "$TMP/m3.json" 2>&1); then
  ok "batch input files beside the journals are skipped"
else
  bad "batch input files broke the tool: $out"
fi
rm "$TMP/j/c0-taskbatch-0-tasks.json"

rm "$TMP/j/cal-c0-taskbatch-3.json"
if python3 -I "$TOOL" --calibrate "$TMP/cal.json" --journals "$TMP/j" --out "$TMP/m2.json" 2>/dev/null; then
  bad "an incomplete calibration was accepted"
else
  ok "a task without all its runs is refused"
fi

echo "agentbench-v3-measured-set: $pass passed, $fail failed"
[ "$fail" = 0 ]
