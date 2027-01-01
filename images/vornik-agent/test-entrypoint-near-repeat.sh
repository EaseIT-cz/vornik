#!/usr/bin/env bash
# GitHub #1019 (agent runtime contract design §8.2c; found at production,
# 2026-12-24, task_20261224224808_dba0fc2ff09452ed): the triage put one label on
# eleven different issues, and the near-repeat detector stopped the step at the
# twelfth, because it leaves numbers out of the comparison. Sourced, as the other
# entrypoint tests are, so the real function runs.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ -n "${VORNIK_HELPER_DIR:-}" ]; then export PATH="$VORNIK_HELPER_DIR:$PATH"; fi
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export WORKSPACE="$tmp" INPUT_FILE="$tmp/task.json" OUTPUT_FILE="$tmp/result.json"
printf '%s\n' '{"config":{"permissions":{"allowedTools":["file_read"]}}}' > "$INPUT_FILE"
source "$here/entrypoint.sh"

fail() { echo "FAIL: $*" >&2; exit 1; }
same() { [ "$(near_call_sig "$1" "$2")" = "$(near_call_sig "$1" "$3")" ]; }

if same forge_add_labels '{"repo":"o/r","number":184,"labels":["triage:consider"]}' '{"repo":"o/r","number":229,"labels":["triage:consider"]}'; then
    fail "one label on two different issues is two pieces of work"
fi
if same forge_get_issue '{"repo":"o/r","number":"18"}' '{"repo":"o/r","number":"19"}'; then
    fail "a number given as text names an issue too"
fi
# Inching through one issue still counts, and so does a run_shell window.
same forge_get_issue '{"repo":"o/r","number":18,"offset":100}' '{"repo":"o/r","number":18,"offset":200}' || fail "paging within one issue must still count"
same forge_list_issues '{"repo":"o/r","page":1}' '{"repo":"o/r","page":2}' || fail "paging a list must still count"
same run_shell '{"command":"sed -n 175,270p a.go"}' '{"command":"sed -n 176,280p a.go"}' || fail "a sliding window must still count"
same run_shell '{"command":"x 1","number":1}' '{"command":"x 1","number":2}' || fail "only a forge tool's number names a thing"
same forge_get_issue 'not json 1' 'not json 2' || fail "arguments that are not JSON fall back to the text"
# The loop uses the function these cases test.
grep -q 'near_sig="$(near_call_sig "$tc_name" "$tc_args")"' "$here/entrypoint.sh" || fail "the loop does not use near_call_sig"

echo "near repeat: OK"
