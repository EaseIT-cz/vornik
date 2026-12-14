#!/usr/bin/env bash
# shellcheck disable=SC2016 # the grep patterns match literal $VORNIKCTL and $OUTDIR in the script
# agentbench-reproduce-learn-every_test.sh — --learn-every N runs
# `bench agent learn` after every warm-up task batch and never in the
# measured pass (GitHub #1062 E; agent-quality benchmark design, amendment
# 2026-12-10 #1062 E). The command decides when a tick is due, so the script
# calls it after each batch; the decision is unit-tested in Go (LearnDue).
set -euo pipefail
fail() { echo "FAIL: $*" >&2; exit 1; }
script="$(cd "$(dirname "$0")" && pwd)/agentbench-reproduce.sh"

grep -qE -- '--learn-every\) +LEARN_EVERY="\$2"; shift 2 ;;' "$script" || fail "no --learn-every flag"
grep -qE '^GATE_POLICY="".*LEARN_EVERY=0' "$script" || fail "LEARN_EVERY does not default to 0"
call=$(grep -n '"\$VORNIKCTL" bench agent learn --run-dir "\$OUTDIR" --every "\$LEARN_EVERY"' "$script" | cut -d: -f1)
[ -n "$call" ] || fail "the script never runs bench agent learn with the run directory and N"
guard=$(sed -n "$((call - 1))p" "$script")
grep -qE '\[ "\$LEARN_EVERY" -gt 0 \] && \[ "\$PHASE" = warmup \]' <<<"$guard" \
    || fail "learn is not limited to a warm-up pass with --learn-every set: $guard"
if ! grep -A1 -E 'bench agent learn --run-dir' "$script" | grep '|| fail' >/dev/null; then fail "a failed learn call does not stop the pass"; fi
grep -qE 'fail "--learn-every needs task batches' "$script" || fail "--learn-every without task batches is not refused"
echo "PASS agentbench-reproduce-learn-every_test"
