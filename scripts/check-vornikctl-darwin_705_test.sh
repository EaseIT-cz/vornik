#!/usr/bin/env bash
# GitHub #705 (CI pipeline design, "Amendment 2026-12-01: the Linux darwin
# guard covers every package the native macOS run tests"). The native macOS
# run (the CE template's macos-check, run by publish-ce's macos-native before
# the CE tag) is the only test on a Mac and needs hosted minutes. The Linux
# guard, make check-vornikctl-darwin on the self-hosted runner, must compile
# for darwin, test files included, every package that run tests, so a darwin
# compile break in test code shows on every CI run instead of first at a
# release. This test fails when the template gains a package the guard lacks.
set -euo pipefail
cd "$(dirname "$0")/.."
tmpl=scripts/public-ce-templates/macos.yaml
# The CE tree has no template and skips; an Enterprise tree that lost the
# template (a moved path) fails instead of skipping forever (review 42af).
if [ ! -f "$tmpl" ]; then
  [ -f .goreleaser.enterprise.yaml ] && { echo "FAIL: $tmpl is missing in the Enterprise tree"; exit 1; }
  echo "check-vornikctl-darwin_705_test: SKIP (no CE template: not the Enterprise tree)"; exit 0
fi

recipe="$(make -n check-vornikctl-darwin 2>/dev/null)"
[ -n "$recipe" ] || { echo "FAIL: make -n check-vornikctl-darwin printed nothing"; exit 1; }

pkgs="$(python3 - "$tmpl" <<'PY'
import re, sys, yaml
d = yaml.safe_load(open(sys.argv[1]))
seen = []
for step in d["jobs"]["macos-check"]["steps"]:
    # A go test command runs to the end of its line or the first | ; & ),
    # so a -run regexp's alternation never reads as a package.
    for m in re.finditer(r"go test\b([^\n|;&)]*)", step.get("run") or ""):
        for tok in m.group(1).split():
            if tok.startswith("./") and tok not in seen:
                seen.append(tok)
print("\n".join(seen))
PY
)"
n="$(grep -c . <<<"$pkgs" || true)"
[ "$n" -ge 3 ] || { echo "FAIL: found $n package(s) in the template's macos-check go test steps; expected at least 3"; exit 1; }

fail=0
for p in $pkgs; do
  # Each package must be compiled with its tests for darwin: go test -c.
  if ! grep -E "GOOS=darwin.*go test -c.*$(printf '%s' "$p" | sed 's/[.]/[.]/g')" <<<"$recipe" >/dev/null; then
    echo "FAIL: check-vornikctl-darwin does not compile $p's tests for darwin (go test -c)"
    fail=1
  fi
done
[ "$fail" = 0 ] || exit 1
echo "check-vornikctl-darwin_705_test: ok ($n packages from macos-check compiled with tests for darwin)"
