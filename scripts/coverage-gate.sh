#!/usr/bin/env bash
#
# coverage-gate.sh — enforce a minimum total coverage on a merged Go
# coverage profile, excluding non-product (test-scaffolding) packages.
#
# The honest coverage number is the MERGED unit + integration + e2e
# profile (see `make test-coverage-merged` / the CI coverage-gate job):
# integration-only code (the Postgres repository layer) and the daemon
# composition root (initHTTPServer and the rest of internal/service's
# container wiring, exercised only by the booted e2e binary) read as
# ~0% in the unit lane but are genuinely covered by the other lanes.
#
# Test-scaffolding packages are excluded from the denominator: they are
# test code, not product code, and have no own-package tests so they
# would drag the number down for no signal.
#
# The security packages have a floor of their own (GitHub #1671): under one
# number for the whole product, a dial guard at 56% passed unseen.
#
# Usage: scripts/coverage-gate.sh <merged-profile> [threshold]
#   threshold defaults to the COVERAGE_THRESHOLD env var, then 80.
#   COVERAGE_FLOORS replaces the list of package floors (the tests use it).
set -euo pipefail

PROFILE="${1:?usage: coverage-gate.sh <merged-profile> [threshold]}"
THRESHOLD="${2:-${COVERAGE_THRESHOLD:-80}}"

# Packages excluded from the product-code denominator. Pure test
# scaffolding: shared contract-suite runners, generated mocks, backend
# test harnesses, and test utilities.
EXCLUDE='/(repotest|mocks|backendtest|testutil)/'

# "<package> <floor>": the packages AGENTS.md section 8 names, and the CLI.
# Each floor is the coverage CI measured on 2026-12-28 (a18c77055), rounded
# down. When a package gains tests, raise its floor; never lower one to pass.
# internal/service, internal/config, internal/executor and
# internal/architecture are not listed: section 8 names single files there.
FLOORS="${COVERAGE_FLOORS-
internal/agentadmin 91
internal/aidisclosure 93
internal/api 86
internal/approval 93
internal/approverdevice 80
internal/brokeractions 93
internal/chatview 97
internal/cli 67
internal/datasubject 91
internal/egressscan 98
internal/httpx/realip 97
internal/mcp 92
internal/memoryfirewall 85
internal/netguard 56
internal/outputguard 96
internal/report 99
internal/retention 84
internal/runtime 93
internal/safepath 87
internal/sandboxtool 94
internal/secrets 98
internal/spawn 91
internal/taintlineage 95
internal/untrusted 94
}"

if [ ! -f "$PROFILE" ]; then
	echo "coverage-gate: profile not found: $PROFILE" >&2
	exit 2
fi

# Rebuild a filtered profile (keep the mode: header, drop excluded
# packages) and let `go tool cover -func` recompute the statement-
# weighted total over what remains.
FILTERED="$(mktemp)"
trap 'rm -f "$FILTERED"' EXIT
head -1 "$PROFILE" >"$FILTERED"
grep -vE '^mode:' "$PROFILE" | grep -vE "$EXCLUDE" >>"$FILTERED" || true

TOTAL="$(go tool cover -func="$FILTERED" | awk '/^total:/{gsub(/%/,"",$3); print $3}')"

echo "coverage-gate: product-code coverage = ${TOTAL}% (threshold ${THRESHOLD}%, excluding test scaffolding)"

FAILED=0
# bc-free float compare via awk.
if awk -v c="$TOTAL" -v t="$THRESHOLD" 'BEGIN{exit !(c+0 < t+0)}'; then
	echo "coverage-gate: FAIL — ${TOTAL}% is below the ${THRESHOLD}% floor" >&2
	FAILED=1
fi

# A listed package the profile does not hold fails too: a package that was
# renamed or never measured must not read as one above its floor.
if ! printf '%s\n' "$FLOORS" | awk '
	NR == FNR { if (NF == 2) { floor[$1] = $2; n++ } else if (NF) { print "bad floor: " $0; bad = 1 } next }
	/^mode:/ { next }
	{
		pkg = $1; sub(/:.*/, "", pkg); sub(/\/[^\/]*$/, "", pkg)
		if (!sub(/^.*\/internal\//, "internal/", pkg)) next
		all[pkg] += $2; if ($3 > 0) hit[pkg] += $2
	}
	END {
		for (p in floor) {
			if (!all[p]) { print p " is not in the profile"; bad = 1; continue }
			c = 100 * hit[p] / all[p]
			if (c < floor[p]) { printf "%s: %.1f%% is below its floor of %s%%\n", p, c, floor[p]; bad = 1 }
		}
		print n + 0 " packages have a floor of their own"
		if (!n) { print "no floors: the list is empty"; bad = 1 }
		exit bad
	}' - "$FILTERED" | sort | sed 's/^/coverage-gate: /'; then
	echo "coverage-gate: FAIL — a package with a floor of its own is below it, or was not measured" >&2
	FAILED=1
fi

[ "$FAILED" = 0 ] || exit 1
echo "coverage-gate: PASS"
