#!/usr/bin/env bash
# GitHub #606 (collaborative-steps design §2.2, §2.2a): a task.json with a
# `decide` block runs the no-model decider. The entrypoint never calls the
# model, maps decision.json's result to result.json, and the winner ends up
# applied to the task's worktree, uncommitted, for the merge-back to commit.
# SC2016: the fixtures are shell scripts written literally, so their $1/$2
# must not expand here. SC2015: `[ ] && ok || bad` reporters, as in the
# sibling tests. SC2329: llm_call is invoked indirectly by main (it must
# never be). SC1091: entrypoint.sh is sourced by path.
# shellcheck disable=SC2016,SC2015,SC2329,SC1091
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ep="$here/entrypoint.sh"
if [ -n "${VORNIK_HELPER_DIR:-}" ]; then export PATH="$VORNIK_HELPER_DIR:$PATH"; fi
if ! command -v vornik-agent-helper >/dev/null 2>&1; then
  if [ -n "${VORNIK_HELPER_DIR:-}" ]; then
    echo "FAIL: vornik-agent-helper not found in VORNIK_HELPER_DIR=$VORNIK_HELPER_DIR (the suite would examine nothing)" >&2
    exit 1
  fi
  echo "SKIP: vornik-agent-helper not built (run via make test-agent-shell)"
  exit 0
fi

fail=0
bad() { echo "FAIL: $*" >&2; fail=1; }
ok() { echo "ok: $*"; }
g() { git -C "$1" -c user.name=t -c user.email=t@e "${@:2}"; }

# make_case <check-body-for-candidate-2> — a project at its base commit, two
# candidate patches staged where the executor stages them.
run_case() {
  local good_body="$1" dir
  dir="$(mktemp -d)"
  mkdir -p "$dir/ws/project" "$dir/ws/artifacts/in" "$dir/in" "$dir/out"
  local p="$dir/ws/project"
  git -C "$p" init -q
  printf '#!/bin/sh\necho $(( $1 - $2 ))\n' > "$p/calc.sh"
  printf '#!/bin/sh\n[ "$(sh calc.sh 2 3)" = 5 ]\n' > "$p/check.sh"
  g "$p" add . && g "$p" commit -qm base
  local base; base=$(git -C "$p" rev-parse HEAD)
  printf '#!/bin/sh\necho $(( $1 * $2 ))\n' > "$p/calc.sh"
  git -C "$p" diff > "$dir/ws/artifacts/in/aaaa-candidate.patch"
  printf '%s' "$good_body" > "$p/calc.sh"
  git -C "$p" diff > "$dir/ws/artifacts/in/bbbb-candidate.patch"
  git -C "$p" checkout -q -- calc.sh
  jq -n --arg base "$base" '{taskId:"t",projectId:"p",swarm:{swarmId:"s",role:"implementer"},
    workflow:{workflowId:"w",stepId:"decide",executionId:"x"},context:{prompt:"decide"},
    config:{timeoutSeconds:120,permissions:{allowedTools:[]}},
    decide:{base_commit:$base,command:"sh check.sh",timeout_s:10,max_total_s:60,
      protected:["**/*_test.*"],candidate_name:"candidate.patch",
      candidates:[{branch:"attempt-1",model:"m-a",path:"artifacts/in/aaaa-candidate.patch"},
                  {branch:"attempt-2",model:"m-b",path:"artifacts/in/bbbb-candidate.patch"}]}}' > "$dir/in/task.json"
  (
    export WORKSPACE="$dir/ws" INPUT_FILE="$dir/in/task.json" OUTPUT_FILE="$dir/out/result.json"
    unset VORNIK_API_URL VORNIK_MEM_URL VORNIK_LLM_API_KEY
    # shellcheck source=images/vornik-agent/entrypoint.sh
    source "$ep"
    llm_call() { echo called > "$dir/llm-called"; return 1; }
    set +e
    main > "$dir/main.log" 2>&1
    echo $? > "$dir/rc"
  )
  printf '%s' "$dir"
}

# --- 1. A passing candidate wins and is applied -----------------------------
d=$(run_case '#!/bin/sh
echo $(( $1 + $2 ))
')
[ -f "$d/llm-called" ] && bad "decide mode called the model"
[ "$(jq -r .status "$d/out/result.json")" = "COMPLETED" ] && ok "a winner completes the step" || bad "status $(jq -r .status "$d/out/result.json"): $(jq -r .message "$d/out/result.json")"
[ "$(jq -r .winner "$d/ws/artifacts/out/decision.json")" = "attempt-2" ] && ok "attempt-2 won" || bad "winner $(jq -r .winner "$d/ws/artifacts/out/decision.json")"
# The winner is applied to the worktree's files, uncommitted: the task's
# merge-back commits it (design §2.2a, corrected 2026-12-12; the container's
# .git is read-only).
[ "$(git -C "$d/ws/project" status --porcelain)" = " M calc.sh" ] && [ "$(sh "$d/ws/project/calc.sh" 2 3)" = 5 ] \
  && ok "the winner is applied to the task's worktree" || bad "worktree: $(git -C "$d/ws/project" status --porcelain)"
msg=$(git -C "$d/ws/project" log -1 --format=%s)
[ "$msg" = "base" ] && ok "the decider makes no commit" || bad "last commit: $msg"

# --- 2. No candidate passes ---------------------------------------------------
d=$(run_case '#!/bin/sh
echo $(( $1 / $2 ))
')
case "$(jq -r .message "$d/out/result.json")" in
  decide_no_passing_candidate:*) ok "no passing candidate fails with its class" ;;
  *) bad "message: $(jq -r .message "$d/out/result.json")" ;;
esac
[ "$(jq -r .status "$d/out/result.json")" = "FAILED" ] || bad "status $(jq -r .status "$d/out/result.json")"

exit $fail
