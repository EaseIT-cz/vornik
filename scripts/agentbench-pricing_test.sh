#!/usr/bin/env bash
# shellcheck disable=SC2015,SC2016,SC2034 # ok/bad return 0; a literal grep pattern; vars read by the evaluated function
# Tests for the reproduce script's pricing table (GitHub #1004 finding 10,
# agent-quality benchmark design §12.49): it finds the bench daemon's
# pricing.yaml where the daemon looks and passes it to bench agent run.
#
# Run: bash scripts/agentbench-pricing_test.sh
set -u
SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/agentbench-reproduce.sh"
pass=0
fail=0
ok() { echo "PASS: $1"; pass=$((pass + 1)); }
bad() { echo "FAIL: $1"; fail=$((fail + 1)); }

def=$(grep -E '^pricing_file\(\) \{.*\}$' "$SCRIPT") || { echo "FAIL: no one-line pricing_file() in the script"; exit 1; }
eval "$def"
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
DAEMON_CONFIG="$d/config.yaml"
unset VORNIK_BENCH_PRICING
[ -z "$(pricing_file)" ] && ok "no table found: nothing passed" || bad "found a table that does not exist"
touch "$d/pricing.yaml"
[ "$(pricing_file)" = "$d/pricing.yaml" ] && ok "pricing.yaml beside the config" || bad "got $(pricing_file)"
mkdir -p "$d/configs" && touch "$d/configs/pricing.yaml"
[ "$(pricing_file)" = "$d/configs/pricing.yaml" ] && ok "configs/pricing.yaml first, as the daemon looks" || bad "got $(pricing_file)"
VORNIK_BENCH_PRICING="$d/override.yaml"
touch "$VORNIK_BENCH_PRICING"
[ "$(pricing_file)" = "$d/override.yaml" ] && ok "VORNIK_BENCH_PRICING wins" || bad "got $(pricing_file)"
[ "$(grep -c '${PRICING:+--pricing "$PRICING"}' "$SCRIPT")" = 2 ] && ok "both bench agent run calls pass --pricing" || bad "--pricing not passed on both run calls"

echo "agentbench-pricing: $pass passed, $fail failed"
[ "$fail" = 0 ]
