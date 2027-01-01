#!/usr/bin/env bash
# Regression guard for the per-step prompt-token budget. The full LLM loop is
# integration-owned; this pins the deterministic helpers and static call path.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ep="$here/entrypoint.sh"
tmp="$(mktemp -d)"
cleanup() {
  rm -rf "$tmp"
}
trap cleanup EXIT

export WORKSPACE="$tmp"
export INPUT_FILE="$tmp/task.json"
export OUTPUT_FILE="$tmp/result.json"
export VORNIK_STEP_PROMPT_TOKEN_BUDGET=12345
export VORNIK_LLM_MODEL="test-model"
export VORNIK_LLM_CONTEXT_SIZE=64000
export VORNIK_LLM_MAX_TOKENS=1024

printf '%s\n' '{"config":{"permissions":{"allowedTools":["file_read"]}}}' > "$INPUT_FILE"

# shellcheck source=images/vornik-agent/entrypoint.sh
source "$ep"

[ "$(step_prompt_token_budget)" = "12345" ] || {
  echo "FAIL: valid prompt-token budget was not parsed" >&2
  exit 1
}

STEP_PROMPT_TOKEN_BUDGET=not-a-number
[ "$(step_prompt_token_budget)" = "0" ] || {
  echo "FAIL: invalid prompt-token budget should disable the guard" >&2
  exit 1
}

STEP_PROMPT_TOKEN_BUDGET=-1
[ "$(step_prompt_token_budget)" = "0" ] || {
  echo "FAIL: negative prompt-token budget should disable the guard" >&2
  exit 1
}
STEP_PROMPT_TOKEN_BUDGET=12345

msgs="$tmp/messages.json"
tools="$tmp/tools.json"
req="$tmp/request.json"
printf '%s\n' '[{"role":"system","content":"sys"},{"role":"user","content":"work"}]' > "$msgs"
printf '%s\n' '[{"type":"function","function":{"name":"file_read","parameters":{"type":"object","properties":{}}}}]' > "$tools"

build_llm_request_file "$req" "$msgs" "$tools" "role_result" "" "null"
jq -e '.model == "test-model"' "$req" >/dev/null
jq -e '.messages | length == 2' "$req" >/dev/null
jq -e '.tools | length == 1' "$req" >/dev/null
jq -e '.max_tokens == 1024' "$req" >/dev/null
jq -e '.options.num_ctx == 64000' "$req" >/dev/null

empty_tools="$tmp/empty-tools.json"
printf '[]\n' > "$empty_tools"
build_llm_request_file "$req" "$msgs" "$empty_tools" "role_result" "" "null"
jq -e '.tools == []' "$req" >/dev/null

entrypoint_text="$(cat "$ep")"
case "$entrypoint_text" in
  *"TOTAL_PROMPT_TOKENS_ESTIMATED"* ) ;;
  *) echo "FAIL: prompt-token guard does not track estimated cumulative usage" >&2; exit 1 ;;
esac
case "$entrypoint_text" in
  *"PROMPT_TOKEN_BUDGET_FINAL_CALL=1"* ) ;;
  *) echo "FAIL: prompt-token guard does not arm a final-call sentinel" >&2; exit 1 ;;
esac
case "$entrypoint_text" in
  *"printf '[]\\n' > \"\$WORKSPACE/.empty_tools.json\""* ) ;;
  *) echo "FAIL: prompt-token guard does not force an empty tool list" >&2; exit 1 ;;
esac
case "$entrypoint_text" in
  *"outcome \"prompt_token_budget\""* | *"prompt_token_budget"* ) ;;
  *) echo "FAIL: prompt-token guard outcome is not surfaced" >&2; exit 1 ;;
esac

STEP_ID=prompt-budget-test
TOTAL_PROMPT_TOKENS=100
TOTAL_PROMPT_TOKENS_ESTIMATED=250
TOTAL_COMPLETION_TOKENS=20
TOTAL_CACHE_CREATION_TOKENS=0
TOTAL_CACHE_READ_TOKENS=0
TOTAL_ITERATIONS=2
MAX_REQUEST_BYTES=900
MAX_PROMPT_TOKENS_ESTIMATE=300
MAX_PROMPT_TOKENS_ACTUAL=120
PROMPT_TOKEN_BUDGET_DETAIL="test prompt budget detail"
BUDGET_TRIPWIRE_DETAIL=""
write_result "COMPLETED" "done" "" 0
# agentOutcome, not outcome (renamed 2026-08-19): top-level `outcome` is the
# LEAD's workflow decision (checkpoint / external_wait / closure_request). The
# agent's quality label shared that field and, being injected after the
# structured merge, silently overwrote a lead recovery decision — which failed
# every recovery attempt. The daemon still accepts the legacy name from an older
# image; the agent no longer writes it.
jq -e '.agentOutcome == "prompt_token_budget"' "$OUTPUT_FILE" >/dev/null
jq -e '.agentOutcomeDetail == "test prompt budget detail"' "$OUTPUT_FILE" >/dev/null
# Guard the collision itself: the quality label must not reappear in `outcome`.
jq -e '.outcome == null' "$OUTPUT_FILE" >/dev/null
jq -e '.usage.prompt_tokens == 100' "$OUTPUT_FILE" >/dev/null
jq -e '.usage.prompt_tokens_estimated_total == 250' "$OUTPUT_FILE" >/dev/null

# Cached input (GitHub #1236): the whole input counts against the budget, only
# the fresh part is billed at the input price, and an older daemon's reply, which
# gives one number, is reported as such.
check_usage() { # NAME REPLY WANT(in p cached exclude cost)
  TOTAL_PROMPT_TOKENS=0 TOTAL_COMPLETION_TOKENS=0 TOTAL_CACHE_CREATION_TOKENS=0 TOTAL_CACHE_READ_TOKENS=0
  MAX_PROMPT_TOKENS_ACTUAL=0 TOTAL_COST_USD=0 PROMPT_TOKENS_EXCLUDE_CACHE=true
  LLM_COST_INPUT_PER_M=1 LLM_COST_OUTPUT_PER_M=2 LLM_COST_CACHE_READ_PER_M=0.1 LLM_COST_CACHE_WRITE_PER_M=1.25
  account_llm_usage "$2"
  local got="$MAX_PROMPT_TOKENS_ACTUAL $TOTAL_PROMPT_TOKENS $TOTAL_CACHE_READ_TOKENS $PROMPT_TOKENS_EXCLUDE_CACHE $TOTAL_COST_USD"
  [ "$got" = "$3" ] || { echo "FAIL: $1: got '$got', want '$3'" >&2; exit 1; }
}
check_usage "cached apart" '{"usage":{"prompt_tokens":1000000,"fresh_prompt_tokens":200000,"cache_read_tokens":800000,"completion_tokens":0}}' \
  "1000000 200000 800000 true 0.280000"
check_usage "all cached" '{"usage":{"prompt_tokens":800000,"fresh_prompt_tokens":0,"cache_read_tokens":800000}}' \
  "800000 0 800000 true 0.080000"
check_usage "older daemon" '{"usage":{"prompt_tokens":1000000,"completion_tokens":0,"prompt_tokens_details":{"cached_tokens":800000}}}' \
  "1000000 1000000 800000 false 1.000000"
check_usage "usage is not an object" '{"usage":"rate_limit_exceeded"}' "0 0 0 true 0"
[ "$_in $_p $_cr $_est_cost" = "0 0 0 0" ] || { echo "FAIL: a malformed usage left the last reply's counts" >&2; exit 1; }

# The provider's own cost (GitHub #1240): counted instead of the estimate, a 0
# included; a call without one is estimated and its tokens are kept apart; a
# step without any reports nothing, so an older daemon's step is unchanged.
check_cost() { # NAME WANT_TOTAL WANT_REPORT REPLY...
  local name="$1" total="$2" report="$3" got
  shift 3
  TOTAL_PROMPT_TOKENS=0 TOTAL_COMPLETION_TOKENS=0 TOTAL_CACHE_CREATION_TOKENS=0 TOTAL_CACHE_READ_TOKENS=0
  TOTAL_COST_USD=0 PROMPT_TOKENS_EXCLUDE_CACHE=true TOTAL_PROVIDER_COST_USD=""
  UNREPORTED_PROMPT_TOKENS=0 UNREPORTED_COMPLETION_TOKENS=0 UNREPORTED_CACHE_CREATION_TOKENS=0 UNREPORTED_CACHE_READ_TOKENS=0
  for reply in "$@"; do account_llm_usage "$reply"; done
  got="$TOTAL_COST_USD"
  [ "$got" = "$total" ] || { echo "FAIL: $name: total '$got', want '$total'" >&2; exit 1; }
  write_result "COMPLETED" "done" "" 0
  got=$(jq -c '.usage | {c: (.provider_cost_usd | if . == null then . else . + 0 end), u: .unreported_tokens} | del(..|nulls)' "$OUTPUT_FILE")
  [ "$got" = "$report" ] || { echo "FAIL: $name: report '$got', want '$report'" >&2; exit 1; }
}
charged='{"usage":{"prompt_tokens":1000000,"fresh_prompt_tokens":1000000,"completion_tokens":0,"provider_cost_usd":0.25}}'
free='{"usage":{"prompt_tokens":1000000,"fresh_prompt_tokens":1000000,"completion_tokens":0,"provider_cost_usd":0}}'
tiny='{"usage":{"prompt_tokens":10,"fresh_prompt_tokens":10,"completion_tokens":0,"provider_cost_usd":1.2e-7}}'
silent='{"usage":{"prompt_tokens":300000,"fresh_prompt_tokens":200000,"cache_read_tokens":100000,"completion_tokens":50000}}'
none='"u":{"prompt":0,"completion":0,"cache_creation":0,"cache_read":0}'
check_cost "every call charged" 0.500000 '{"c":0.5,'"$none"'}' "$charged" "$charged"
check_cost "a free model" 0.000000 '{"c":0,'"$none"'}' "$free"
# Rounding to six decimals, as the estimate is, would lose a cost this small.
account_llm_usage "$tiny"
provider_cost_json | jq -e '.provider_cost_usd > 1.1e-7' >/dev/null || { echo "FAIL: a cost below a millionth was rounded away" >&2; exit 1; }
check_cost "some calls charged" 0.560000 '{"c":0.25,"u":{"prompt":200000,"completion":50000,"cache_creation":0,"cache_read":100000}}' "$charged" "$silent"
check_cost "no call charged" 0.310000 '{}' "$silent"
[ "$LAST_ITERATION_COST_USD" = 0.310000 ] || { echo "FAIL: the budget check lost the estimate" >&2; exit 1; }

echo "OK: prompt-token budget helper and finalization path are pinned"
