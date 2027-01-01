#!/usr/bin/env bash
# Issue #319: exercise role gate, server auth/attribution and six operations
# through the real exec_tool seam; curl is deterministic and never leaves host.
# The sourced exec_tool invokes each curl stub indirectly.
# shellcheck disable=SC1091,SC2329
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export WORKSPACE="$tmp" INPUT_FILE="$tmp/task.json" OUTPUT_FILE="$tmp/result.json"
export VORNIK_API_URL=http://api.local VORNIK_API_KEY=test-key VORNIK_EXECUTION_ID=env-exec
names='["forge_list_issues","forge_get_issue","forge_list_labels","forge_add_labels","forge_set_labels","forge_close_issue","forge_add_comment","forge_move_label","forge_set_customer_line","forge_run_counts"]'
jq -n --argjson names "$names" '{projectId:"proj",workflow:{executionId:"exec"},config:{permissions:{allowedTools:$names}}}' > "$INPUT_FILE"
# shellcheck source=images/vornik-agent/entrypoint.sh
source "$here/entrypoint.sh"
tool_definitions | jq -e --argjson names "$names" '[.[].function.name] as $got | all($names[]; . as $n | $got | index($n) != null)' >/dev/null || { echo 'FAIL: forge issue tools missing from advertisement' >&2; exit 1; }
CURL_RESPONSE='{"body":"<untrusted_text>issue JSON</untrusted_text>","provenance":"third_party"}'
CURL_CODE=200
curl() {
    printf '%s\n' "$@" > "$tmp/curl-args"
    cat > "$tmp/curl-body"
    printf '%s\n%s' "$CURL_RESPONSE" "$CURL_CODE"
}
for op in list_issues get_issue list_labels add_labels set_labels close_issue; do
    out="$(exec_tool "forge_$op" '{"repo":"org/repo","number":9,"labels":["bug"],"filter":{"state":"open","page":2},"duplicate_of":3,"explanation":"Already fixed"}')"
    [ "$out" = '<untrusted_text>issue JSON</untrusted_text>' ]
    jq -e --arg op "$op" '.operation==$op and .repo=="org/repo" and .number==9 and .labels==["bug"] and .filter.page==2 and .duplicate_of==3 and .explanation=="Already fixed" and (has("token")|not)' "$tmp/curl-body" >/dev/null
    for arg in 'http://api.local/api/v1/projects/proj/forge/issues' 'X-API-Key: test-key' 'X-Execution-ID: exec' POST; do
        grep -Fxq -- "$arg" "$tmp/curl-args"
    done
done
# #965: the grooming tools forward body, from, to and sha, and nothing else.
for op in add_comment move_label; do
    out="$(exec_tool "forge_$op" '{"repo":"org/repo","number":9,"body":"status","from":"release:next","to":"release:current","sha":"abc1234"}')"
    [ "$out" = '<untrusted_text>issue JSON</untrusted_text>' ]
    jq -e --arg op "$op" '.operation==$op and .number==9 and .body=="status" and .from=="release:next" and .to=="release:current" and .sha=="abc1234" and (has("token")|not)' "$tmp/curl-body" >/dev/null
done
# #1180: the customer line was refused as an unknown argument, so no agent
# could ever write one.
out="$(exec_tool forge_set_customer_line '{"repo":"org/repo","number":9,"line":"You get reports on time."}')"
[ "$out" = '<untrusted_text>issue JSON</untrusted_text>' ] || { echo "FAIL: customer line refused: $out" >&2; exit 1; }
jq -e '.operation=="set_customer_line" and .number==9 and .line=="You get reports on time."' "$tmp/curl-body" >/dev/null
# #986: forge_run_counts forwards its operation and repo (never a token); with
# no repo the daemon uses the project's one repository.
out="$(exec_tool forge_run_counts '{"repo":"org/repo","number":9}')"
[ "$out" = '<untrusted_text>issue JSON</untrusted_text>' ]
jq -e '.operation=="run_counts" and .repo=="org/repo" and (has("token")|not)' "$tmp/curl-body" >/dev/null
exec_tool forge_run_counts '{}' >/dev/null
jq -e '.operation=="run_counts" and .repo==null' "$tmp/curl-body" >/dev/null
# #1046: an argument outside the request's fields is refused by name before
# any network call, not dropped. A listing that put page and state at the top
# level got page 1 every time; a token is refused, never forwarded.
curl() { echo 'FAIL: an unknown argument reached the network' >&2; exit 98; }
out="$(exec_tool forge_list_issues '{"repo":"org/repo","state":"open","page":2}')"
[[ "$out" == *'unknown forge argument(s): page, state'* && "$out" == *'inside filter'* ]] || { echo "FAIL: flat paging not refused: $out" >&2; exit 1; }
out="$(exec_tool forge_close_issue '{"repo":"org/repo","number":9,"token":"never-forward"}')"
[[ "$out" == *'unknown forge argument(s): token'* ]] || { echo "FAIL: token not refused: $out" >&2; exit 1; }
curl() {
    printf '%s\n' "$@" > "$tmp/curl-args"
    cat > "$tmp/curl-body"
    printf '%s\n%s' "$CURL_RESPONSE" "$CURL_CODE"
}
# Refusal and transport failures are usable errors, never empty results.
CURL_RESPONSE='{"refusal":"role may not close issues"}'
[ "$(exec_tool forge_close_issue '{"repo":"org/repo","number":9}')" = 'role may not close issues' ]
CURL_CODE=403
out="$(exec_tool forge_get_issue '{"repo":"org/repo","number":9}')"
[[ "$out" == *'HTTP 403'* ]]
CURL_CODE=200
CURL_RESPONSE='{"body":"partial [truncated]","truncated":true}'
[ "$(exec_tool forge_list_issues '{"repo":"org/repo"}')" = 'partial [truncated]' ]
for invalid in '{}' '{"body":""}' '{"body":{}}' 'invalid json'; do
    CURL_RESPONSE="$invalid"
    [ "$(exec_tool forge_list_issues '{"repo":"org/repo"}')" = '{"error":"invalid forge response"}' ]
done
[[ "$(handle_forge_issue list_issues 'invalid json' 2>/dev/null)" == *'invalid forge arguments'* ]]
curl() { return 7; }
[ "$(exec_tool forge_list_issues '{"repo":"org/repo"}')" = '{"error":"forge request failed"}' ]
# Gate precedes HTTP dispatch and advertisement; denied call never invokes curl.
curl() { echo 'FAIL: denied tool reached network' >&2; exit 99; }
printf '%s\n' '{"projectId":"proj","config":{"permissions":{"allowedTools":[]}}}' > "$INPUT_FILE"
tool_definitions | jq -e '[.[].function.name | select(startswith("forge_"))] | length==0' >/dev/null
[[ "$(exec_tool forge_close_issue '{"repo":"org/repo","number":9}')" == *'not allowed for this role'* ]]
jq -n --argjson names "$names" '{projectId:"proj",config:{permissions:{allowedTools:$names}}}' > "$INPUT_FILE"
unset VORNIK_API_URL
tool_definitions | jq -e '[.[].function.name | select(startswith("forge_"))] | length==0' >/dev/null
[[ "$(exec_tool forge_list_issues '{"repo":"org/repo"}')" == *'not available'* ]]
export VORNIK_API_URL=http://api.local
printf '{}' > "$INPUT_FILE"
[[ "$(handle_forge_issue list_issues '{}')" == *'not available'* ]]
echo 'OK: forge issue tools gated and attributed at the runtime seam'
