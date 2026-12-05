#!/usr/bin/env bash
# shellcheck disable=SC2016 # the patterns are literal script text, not expansions
# Pins that every bench agent run invocation in the reproduce script writes
# evidence (GitHub #1001, public agent benchmark design §8.2 item 1): a run
# without it cannot become a benchmark submission.
#
# Run: bash scripts/agentbench-evidence-dir_test.sh
set -u
SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/agentbench-reproduce.sh"
runs=$(grep -c '"$VORNIKCTL" bench agent run \\$' "$SCRIPT")
with=$(grep -cF -- '--evidence-dir "$OUTDIR/evidence"' "$SCRIPT")
if [ "$runs" -ge 1 ] && [ "$runs" = "$with" ]; then
  echo "PASS agentbench-evidence-dir_test ($with of $runs run invocation(s) write evidence)"
else
  echo "FAIL: $with of $runs bench agent run invocation(s) pass --evidence-dir" >&2
  exit 1
fi
