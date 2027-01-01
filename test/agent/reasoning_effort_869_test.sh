#!/usr/bin/env bash
# GitHub #869: the agent sends the role's reasoning level as reasoning_effort.
#
# The daemon resolves the level (role, then model) and passes it as
# VORNIK_LLM_REASONING. The agent adds it to the request body as
# reasoning_effort, "off" written "none" (the OpenAI-compatible spelling),
# and sends nothing when the level is unset, which is what it did before.
#
# The jq fragment is checked against the entrypoint verbatim, so this test
# fails if the two drift (the weakness of copying the pipeline inline, as
# response_format_test.sh does).
#
# Found at: production (companion reviews failed on the output cap).
# Regression test at: shell. Lower because: the body is built here; the
# production comparison is the design's B8 last item.

set -u
here=$(cd "$(dirname "$0")" && pwd)
entry="$here/../../images/vornik-agent/entrypoint.sh"
fail=0

# shellcheck disable=SC2016 # a jq program: $reasoning is jq's, not the shell's
fragment='| if $reasoning != "" then . + {"reasoning_effort": (if $reasoning == "off" then "none" else $reasoning end)} else . end'
# GitHub #1259: the thinking cap, in tokens; 0 (unset) sends nothing.
# shellcheck disable=SC2016
budget_fragment='| if $reasoning_budget > 0 then . + {"reasoning_budget_tokens":$reasoning_budget} else . end'
for f in "$fragment" "$budget_fragment"; do
  if ! grep -qF -- "$f" "$entry"; then
    echo "FAIL: the entrypoint's request body does not carry: $f"
    fail=1
  fi
done

body() { # level [cap]
  jq -nc --arg reasoning "$1" --argjson reasoning_budget "${2:-0}" '{"model":"m","messages":[]}'" $fragment $budget_fragment"
}
exact() { # name level cap want-body
  local got; got=$(body "$2" "$3")
  if [ "$got" = "$4" ]; then echo "PASS: $1"; else echo "FAIL: $1: $got, want $4"; fail=1; fi
}
check() { # name level want-substring absent-substring
  local got; got=$(body "$2")
  if [ -n "$3" ] && [[ "$got" != *"$3"* ]]; then echo "FAIL: $1: $got"; fail=1; return; fi
  if [ -n "$4" ] && [[ "$got" == *"$4"* ]]; then echo "FAIL: $1: $got"; fail=1; return; fi
  echo "PASS: $1"
}
check "low is sent as low" low '"reasoning_effort":"low"' ''
check "off is sent as none" off '"reasoning_effort":"none"' ''
check "unset sends nothing" '' '' 'reasoning_effort'
for level in low medium high xhigh max; do
  exact "$level, no cap" "$level" 0 '{"model":"m","messages":[],"reasoning_effort":"'"$level"'"}'
  exact "$level with a cap" "$level" 2048 '{"model":"m","messages":[],"reasoning_effort":"'"$level"'","reasoning_budget_tokens":2048}'
done
exact "a cap alone" '' 2048 '{"model":"m","messages":[],"reasoning_budget_tokens":2048}'

# The real builder, with the environment the daemon sets (GitHub #1259): the
# level and the cap reach every request the step builds, unchanged.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
echo '[{"role":"user","content":"x"}]' > "$tmp/msgs"; echo '[]' > "$tmp/tools"
# shellcheck disable=SC2016 # the inner shell expands it
built() { # level cap
  env VORNIK_LLM_REASONING="$1" VORNIK_LLM_REASONING_BUDGET_TOKENS="$2" bash -c '
    set -u
    eval "$(grep -E "^LLM_(REASONING|REASONING_BUDGET_TOKENS)=" "$1")"
    case "$LLM_REASONING_BUDGET_TOKENS" in ""|*[!0-9]*) exit 3 ;; esac
    eval "$(sed -n "/^build_llm_request_file() {/,/^}/p" "$1")"
    LLM_MODEL=m LLM_CONTEXT_SIZE=0 LLM_MAX_TOKENS=8192
    build_llm_request_file "$2/req" "$2/msgs" "$2/tools" r "" null
    jq -c "[.reasoning_effort, .reasoning_budget_tokens]" "$2/req"' _ "$entry" "$tmp" 2>/dev/null
}
for want in 'xhigh|2048|["xhigh",2048]' 'max||["max",null]' 'off||["none",null]' '||[null,null]' '|2048|[null,2048]'; do
  IFS='|' read -r level cap out <<< "$want"
  got=$(built "$level" "$cap")
  if [ "$got" = "$out" ]; then echo "PASS: built request, level '$level' cap '$cap'"; else echo "FAIL: built request, level '$level' cap '$cap': $got, want $out"; fail=1; fi
done
# Set once and never reassigned: a changed level or cap in one conversation can
# make an engine read the whole prompt again. The one change allowed is the
# lower level after a reply that was all thinking (GitHub #1252;
# test-entrypoint-output-cap.sh, case 8), held in its own variable.
for v in LLM_REASONING LLM_REASONING_BUDGET_TOKENS; do
  n=$(grep -cE "(^|[^A-Z_])$v=" "$entry")
  if [ "$n" = 1 ]; then echo "PASS: $v is assigned once"; else echo "FAIL: $v is assigned $n times"; fail=1; fi
done

if grep -q 'VORNIK_LLM_REASONING' "$entry"; then
  echo "PASS: the entrypoint reads VORNIK_LLM_REASONING"
else
  echo "FAIL: the entrypoint does not read VORNIK_LLM_REASONING"; fail=1
fi

# B6: the output-cap report says where the tokens went. The jq the
# entrypoint runs reads reasoning_bytes and an unreported token count as
# "unknown", not 0.
resp='{"usage":{"completion_tokens":8192,"reasoning_bytes":51234}}'
rb=$(printf '%s' "$resp" | jq -r '.usage.reasoning_bytes // 0')
rt=$(printf '%s' "$resp" | jq -r '.usage.completion_tokens_details.reasoning_tokens // "unknown"')
# shellcheck disable=SC2016 # the literal text of the entrypoint's log line
if [ "$rb" = 51234 ] && [ "$rt" = unknown ] && grep -qF 'reasoning_bytes=$_cap_rbytes reasoning_tokens=$_cap_rtok' "$entry"; then
  echo "PASS: the output-cap report carries reasoning bytes and tokens"
else
  echo "FAIL: output-cap reasoning report (bytes $rb, tokens $rt)"; fail=1
fi

[ "$fail" = 0 ] && echo "reasoning_effort_869_test.sh: PASS"
exit "$fail"
