#!/usr/bin/env bash
# test-entrypoint-warm-step-prompt.sh — every task of a warm container writes
# its own step_prompt.json (GitHub #1335: only the container's first task did,
# because STEP_PROMPT_WRITTEN was never reset), and its tools name the task they
# run for, not the one the container was started for.
#
# Runs the real warm_loop and main with the model call stubbed.
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
command -v jq >/dev/null 2>&1 || { echo "FAIL: jq is required" >&2; exit 1; }

# main() builds the user message with the Go helper; `make test-agent-shell`
# names its directory.
[ -z "${VORNIK_HELPER_DIR:-}" ] || PATH="$VORNIK_HELPER_DIR:$PATH"
if ! command -v vornik-agent-helper >/dev/null 2>&1; then
    helper_dir="$HERE/../../build"
    [ -x "$helper_dir/vornik-agent-helper" ] || { echo "FAIL: vornik-agent-helper is required: run make test-agent-shell" >&2; exit 1; }
    PATH="$helper_dir:$PATH"
fi

tmp=$(mktemp -d)
loop=""
# shellcheck disable=SC2317,SC2329 # called by the trap
cleanup() { [ -z "$loop" ] || kill "$loop" 2>/dev/null; rm -rf "$tmp"; }
mkdir -p "$tmp/in" "$tmp/out" "$tmp/ws"
export WORKSPACE="$tmp/ws" INPUT_FILE="$tmp/in/task.json" OUTPUT_FILE="$tmp/out/result.json"
export VORNIK_LLM_ENDPOINT="http://stubbed.invalid" VORNIK_LLM_MODEL="stub" VORNIK_LLM_API_KEY="stub"
unset VORNIK_API_URL VORNIK_API_KEY
# The daemon sets these once, when it starts the container for its first task.
export VORNIK_WARM_MODE=1 VORNIK_TASK_ID="task-one" VORNIK_EXECUTION_ID="exec-task-one"
set +u
# shellcheck disable=SC1091
source "$HERE/entrypoint.sh"
trap cleanup EXIT
set +e

# shellcheck disable=SC2317,SC2329 # called by the sourced main()
llm_call() {
    # A child process, as mcp-bridge is, sees what is exported.
    # shellcheck disable=SC2016
    bash -c 'printf "%s %s" "$VORNIK_TASK_ID" "$VORNIK_EXECUTION_ID"' > "$tmp/ids"
    printf '%s' '{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"answer\":\"done\"}"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}'
}

pass=0; fail=0
ok()  { pass=$((pass+1)); echo "PASS: $1"; }
bad() { fail=$((fail+1)); echo "FAIL: $1" >&2; }

# run_task <task.json> — hands the loop one task as a daemon from before #1335
# does: it removes result.json and .done, not step_prompt.json.
run_task() {
    rm -f "$tmp/out/result.json" "$tmp/out/.done"
    printf '%s\n' "$1" > "$INPUT_FILE"
    : > "$tmp/in/.ready"
    local i
    for i in $(seq 1 600); do
        [ -f "$tmp/out/.done" ] && return 0
        sleep 0.1
    done
    bad "the loop did not finish the task (waited $i tenths of a second)"; tail -20 "$tmp/loop.log" >&2
    return 1
}
task() {
    jq -cn --arg id "$1" '{taskId:$id,projectId:"p",swarm:{role:"worker"},workflow:{stepId:"s",executionId:("exec-" + $id)},
        config:{toolFree:true,permissions:{allowedTools:[]}},context:{prompt:("the prompt of " + $id)}}'
}

( warm_loop ) > "$tmp/loop.log" 2>&1 &
loop=$!

for id in task-one task-two; do
    run_task "$(task "$id")" || break
    if jq -er '.user.body' "$tmp/out/step_prompt.json" 2>/dev/null | grep -q "the prompt of $id"; then
        ok "$id wrote its own prompt"
    else
        bad "$id has no prompt of its own: $(head -c 300 "$tmp/out/step_prompt.json" 2>&1)"
    fi
    if [ "$(cat "$tmp/ids" 2>/dev/null)" = "$id exec-$id" ]; then ok "$id runs its tools under its own ids"; else bad "$id runs its tools as: $(cat "$tmp/ids" 2>&1)"; fi
    if [ "$(jq -r '.status' "$tmp/out/result.json" 2>/dev/null)" = "COMPLETED" ]; then ok "$id completed"; else bad "$id did not complete: $(tail -5 "$tmp/loop.log")"; fi
done

# A decide step calls no model, so it has no prompt: the last one must be gone.
run_task '{"taskId":"task-three","decide":{"candidates":[]}}'
if [ ! -e "$tmp/out/step_prompt.json" ]; then ok "a task without a model call leaves no earlier prompt behind"; else bad "the previous task's prompt was left for the next one"; fi

: > "$tmp/in/.shutdown"
wait "$loop" 2>/dev/null; loop=""
echo "warm step prompt: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
