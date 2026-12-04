#!/usr/bin/env bash
# shellcheck disable=SC2015,SC2016,SC2034 # ok/bad return 0; literal grep patterns; vars read by the evaluated functions
# Tests for the reproduce script's upstream-outage retry (GitHub #996,
# agent-quality benchmark design §12.46.6): a measured batch with upstream
# errors is set aside and re-run up to --upstream-retries times, then kept
# and flagged; a warm-up batch is never re-run. The helpers are one-line
# functions, evaluated here from the script itself.
#
# Run: bash scripts/agentbench-upstream-retry_test.sh
set -u
SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/agentbench-reproduce.sh"
pass=0
fail=0
ok() { echo "PASS: $1"; pass=$((pass + 1)); }
bad() { echo "FAIL: $1"; fail=$((fail + 1)); }

for fn in has_upstream upstream_tries upstream_retry_due journal_usable set_aside_partial flag_upstream; do
  def=$(grep -E "^$fn\(\) \{.*\}$" "$SCRIPT") || { echo "FAIL: no one-line $fn() in the script"; exit 1; }
  eval "$def"
done
UPSTREAM_RETRIES=2
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
hit='{"manifest":{"armPartial":false},"taskRuns":[{"taskId":"a","upstreamErrors":{"PROVIDER_ERROR":1}}]}'
clean='{"manifest":{"armPartial":false},"taskRuns":[{"taskId":"a","otherCallErrors":{"CONTEXT_OVERFLOW":1}}]}'

# A measured batch with upstream errors: due, unusable, set aside, re-run twice.
PHASE=""
j="$d/arm-c0-taskbatch-0.json"
printf '%s' "$hit" > "$j"
upstream_retry_due "$j" && ok "an affected measured batch is due a re-run" || bad "not due"
journal_usable "$j" && bad "an affected batch counts as journaled" || ok "an affected batch does not count as journaled"
out=$(set_aside_partial "$j" "task batch 0")
[ ! -e "$j" ] && [ "$(upstream_tries "$j")" = 1 ] && ok "set aside as .upstream.json (1)" || bad "set-aside: $out"
grep -q "re-run 1 of 2" <<<"$out" && ok "the set-aside is logged with its count" || bad "log: $out"
printf '%s' "$hit" > "$j"
set_aside_partial "$j" "task batch 0" >/dev/null
printf '%s' "$hit" > "$j"
[ "$(upstream_tries "$j")" = 2 ] && ok "the count is the files on disk (2)" || bad "count $(upstream_tries "$j")"
upstream_retry_due "$j" && bad "a third re-run past the cap of 2" || ok "no re-run past the cap"
journal_usable "$j" && ok "after the cap the batch is kept" || bad "not kept after the cap"
flag=$(flag_upstream "$j" "task batch 0")
grep -q "kept and flagged" <<<"$flag" && ok "after the cap it is flagged" || bad "flag: $flag"

# Other call errors only: not a named fault.
c="$d/arm-c0-taskbatch-1.json"
printf '%s' "$clean" > "$c"
upstream_retry_due "$c" && bad "a CONTEXT_OVERFLOW-only batch was re-run" || ok "other call errors do not trigger a re-run"
journal_usable "$c" && ok "a batch without upstream errors is journaled" || bad "clean batch not usable"

# A warm-up batch is never re-run, and not flagged as a fault.
PHASE=warmup
w="$d/arm-c0-taskbatch-2.json"
printf '%s' "$hit" > "$w"
upstream_retry_due "$w" && bad "a warm-up batch was re-run" || ok "a warm-up batch is never re-run"
[ -z "$(flag_upstream "$w" "task batch 2")" ] && ok "a warm-up batch is kept without a flag" || bad "warm-up flagged"

# The loop re-runs the same batch after a journal that is due.
grep -A3 'echo "   task batch $tb: journaled"' "$SCRIPT" | grep -q 'upstream_retry_due "$TBJOURNAL"' &&
  grep -A6 'echo "   task batch $tb: journaled"' "$SCRIPT" | grep -q 'tb=$((tb - 1))' &&
  ok "the batch loop repeats a batch that is due a re-run" || bad "the batch loop does not repeat the batch"

echo "agentbench-upstream-retry: $pass passed, $fail failed"
[ "$fail" = 0 ]
