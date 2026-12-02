#!/usr/bin/env bash
# vornikctl-windows-build_test.sh — vornikctl compiles for windows/amd64, and
# so do the tests of the packages that refuse there (GitHub #672 stage 2,
# design 25 §E2 item 3). The Windows tests cannot run on Linux; compiling
# them here keeps them honest until a Windows host runs them.
# Run: bash scripts/vornikctl-windows-build_test.sh
set -u
cd "$(dirname "$0")/.." || exit 1
fail=0
if out="$(GOOS=windows GOARCH=amd64 go build -o /dev/null ./cmd/vornikctl 2>&1)"; then
  echo "ok   - vornikctl builds for windows/amd64"
else
  echo "FAIL - vornikctl does not build for windows/amd64:"; echo "$out" | head -20; fail=1
fi
for p in spawn agentbridge artifacts filelock cli fileowner memory hostdoctor harnessconfig projectdeps/install; do
  if out="$(GOOS=windows GOARCH=amd64 go test -c -o /dev/null "./internal/$p" 2>&1)"; then
    echo "ok   - internal/$p tests compile for windows/amd64"
  else
    echo "FAIL - internal/$p tests do not compile for windows/amd64:"; echo "$out" | head -10; fail=1
  fi
done
exit "$fail"
