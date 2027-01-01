#!/usr/bin/env bash
# kill-group-guard_test.sh: no shell script may signal its whole process group
# by accident (GitHub #1205). Found at production: on 2026-12-22 and
# 2026-12-23 vornik_tls_test.sh took its "openssl not installed" skip on the
# CI machine vornik-ci-vm193; its EXIT trap ran `kill "${srv:-0}"` with srv
# unset, and `kill 0` ended the Lint job and the runner service with it.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
fail=0

# 1. The incident: the TLS test without openssl, in a session of its own so a
# group signal reaches only this case (python3, because macOS has no setsid). The parent must outlive the test.
mkdir "$tmp/bin"
for c in bash dirname mktemp rm; do ln -s "$(command -v "$c")" "$tmp/bin/$c"; done
cat > "$tmp/parent.sh" <<'P'
PATH="$1" bash "$2" > "$3/out" 2>&1
echo "rc=$?" > "$3/survived"
P
python3 -c 'import subprocess, sys; subprocess.run(sys.argv[1:], start_new_session=True)' \
  bash "$tmp/parent.sh" "$tmp/bin" "$root/contrib/claude-code-companion/scripts/vornik_tls_test.sh" "$tmp"
if ! grep -q '^SKIP: openssl' "$tmp/out"; then
  echo "FAIL: the TLS test did not take its no-openssl skip:"; sed 's/^/  /' "$tmp/out"; fail=1
elif [ "$(cat "$tmp/survived" 2>/dev/null)" != "rc=0" ]; then
  echo "FAIL: the TLS test's skip killed the process that ran it"; fail=1
else
  echo "ok   the TLS test's skip leaves its caller running"
fi

# 2. The class: a kill of 0 (the caller's process group) or of -1 (every
# process of the user), written out or as a variable's default. -1 counts only
# after a signal or `--`: in `kill -1 "$pid"` it is SIGHUP.
sig='-[[:alnum:]]+[[:space:]]+'
end='"?([[:space:];|&)]|$)'
zero="(${sig})?(--[[:space:]]+)?\"?(0${end}|\\\$\\{[[:alnum:]_]+:?-(0|-1)\\})"
all="(${sig}(--[[:space:]]+)?|--[[:space:]]+)\"?-1${end}"
pattern="(^|[^[:alnum:]_-])kill[[:space:]]+(${zero}|${all})"
# shellcheck disable=SC2016 # literal samples
# The pattern must know the incident's own line, or a clean census means nothing.
for bad in "trap 'kill \"\${srv:-0}\" 2>/dev/null' EXIT" 'kill 0' 'kill -TERM 0' '(kill 0)' \
  'kill -9 -1' 'kill -- -1' 'kill -TERM -- -1' 'kill "${pid:--1}"'; do
  grep -qE "$pattern" <<<"$bad" || { echo "FAIL: the census misses: $bad"; fail=1; }
done
# shellcheck disable=SC2016 # literal samples
for good in 'kill -0 "$pid"' 'kill "$pid"' 'kill -TERM "$pid"' 'kill -1 "$pid"' 'kill -- "-$pgid"' 'kill 01234'; do
  if grep -qE "$pattern" <<<"$good"; then echo "FAIL: the census refuses: $good"; fail=1; fi
done
# This file is left out: it holds the samples above. No mapfile: macOS has bash 3.2.
files=()
while IFS= read -r f; do files+=("$f"); done \
  < <(cd "$root" && git ls-files '*.sh' | grep -v '^scripts/kill-group-guard_test\.sh$')
[ "${#files[@]}" -gt 0 ] || { echo "FAIL: examined 0 shell scripts"; exit 1; }
if hits=$(cd "$root" && grep -nE "$pattern" "${files[@]}"); then
  echo "FAIL: a kill that can signal the whole process group:"; printf '%s\n' "$hits"; fail=1
else
  echo "ok   ${#files[@]} shell scripts examined, none can signal its own process group"
fi
exit $fail
