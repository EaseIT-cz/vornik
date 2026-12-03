#!/usr/bin/env bash
# GitHub #993 (enterprise-packaging design, note 2026-12-03). Found at
# e2e-lane (a local snapshot build): goreleaser installed with `go install`
# reports "GitVersion: v2.16.0"; `sort -V` orders "2.18.0" before
# "v2.16.0", so the version floor passed a release too old for
# release.preflight, and the build failed later on a YAML error. This runs
# the real script with a stub goreleaser on PATH.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
script="$here/package-enterprise.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0

stub() { # $1 = the GitVersion line's value
  mkdir -p "$tmp/bin"
  cat >"$tmp/bin/goreleaser" <<STUB
#!/usr/bin/env bash
if [ "\${1:-}" = "--version" ]; then printf '  GitVersion:    %s\n' "$1"; exit 0; fi
echo "stub goreleaser: build must not start" >&2; exit 99
STUB
  chmod +x "$tmp/bin/goreleaser"
}

for v in v2.16.0 2.16.0; do
  stub "$v"
  set +e
  out="$(PATH="$tmp/bin:$PATH" bash "$script" 2>&1)"; rc=$?
  set -e
  if [ "$rc" -eq 1 ] && grep -q "too old" <<<"$out"; then
    echo "ok   - goreleaser $v is refused before the build"
  else
    echo "FAIL - goreleaser $v was not refused (exit $rc): $(tail -2 <<<"$out")" >&2; fails=$((fails+1))
  fi
done

stub v2.18.1
set +e
out="$(PATH="$tmp/bin:$PATH" bash "$script" 2>&1)"; rc=$?
set -e
if grep -q "too old" <<<"$out"; then
  echo "FAIL - goreleaser v2.18.1 was refused as too old" >&2; fails=$((fails+1))
else
  echo "ok   - goreleaser v2.18.1 passes the floor"
fi

[ "$fails" -eq 0 ] || { echo "$fails failure(s)" >&2; exit 1; }
