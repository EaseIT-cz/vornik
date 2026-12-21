#!/usr/bin/env bash
# GitHub #1221 (agent runtime contract design §8.2b; found at production
# 2026-12-20: a repeated forge_list_issues was answered with its whole
# 62,889-byte result each time, until the step died at ~85,000 tokens). With
# result hygiene on, a repeat of a large spilled result gets a pointer, not
# the body; small results and hygiene off keep the body. Sourced, as the
# other entrypoint tests are, so the real function runs.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ep="$here/entrypoint.sh"
if [ -n "${VORNIK_HELPER_DIR:-}" ]; then export PATH="$VORNIK_HELPER_DIR:$PATH"; fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export WORKSPACE="$tmp"
export INPUT_FILE="$tmp/task.json"
export OUTPUT_FILE="$tmp/result.json"
export VORNIK_TOOL_RESULT_HYGIENE=1
printf '%s\n' '{"config":{"permissions":{"allowedTools":["file_read"]}}}' > "$INPUT_FILE"
source "$ep"

fail() { echo "FAIL: $*" >&2; exit 1; }

big="$(head -c 6000 /dev/zero | tr '\0' 'x')"
mkdir -p "$WORKSPACE/.tool_results"
printf '%s' "$big" > "$WORKSPACE/.tool_results/call_big.txt"

out="$(repeat_nudge_result forge_list_issues call_big "$big")"
case "$out" in *'tool_result_read'*'"tool_call_id":"call_big"'*) ;; *) fail "a large spilled repeat must point at tool_result_read with its id: ${out:0:300}" ;; esac
case "$out" in *"$big"*) fail "a large spilled repeat must not carry the body again" ;; esac
[ "${#out}" -lt 1024 ] || fail "the pointer is ${#out} bytes"
case "$out" in *"It is already in this conversation"*) ;; *) fail "a result under the context cap is wholly in context: $out" ;; esac
TOOL_RESULT_CONTEXT_BYTES=1000
out="$(repeat_nudge_result forge_list_issues call_big "$big")"
case "$out" in *"Its first part is already in this conversation, and the rest is paged"*'"offset"'*) ;; *) fail "a result over the context cap must say only its first part is in context: $out" ;; esac
TOOL_RESULT_CONTEXT_BYTES=32768
out="$(repeat_nudge_result forge_list_issues "" "$big")"
case "$out" in *"$big"*) ;; *) fail "with no id the body is returned" ;; esac

small="short listing"
out="$(repeat_nudge_result forge_list_issues call_small "$small")"
case "$out" in *"identical to your previous forge_list_issues call"*"$small"*) ;; *) fail "a small result keeps the body: $out" ;; esac

out="$(repeat_nudge_result forge_list_issues call_unspilled "$big")"
case "$out" in *"$big"*) ;; *) fail "without a spilled copy the body stays the only copy" ;; esac

VORNIK_TOOL_RESULT_HYGIENE=0 TOOL_RESULT_HYGIENE=0 out="$(TOOL_RESULT_HYGIENE=0 repeat_nudge_result forge_list_issues call_big "$big")"
case "$out" in *"$big"*) ;; *) fail "with hygiene off the body is returned" ;; esac

refused="$(exec_tool file_read '{"path":".tool_results/call_big.txt"}')"
case "$refused" in *'tool_result_read'*'"tool_call_id":"call_big"'*) ;; *) fail "the file_read refusal must name the call to make: $refused" ;; esac

echo "repeat nudge: OK"
