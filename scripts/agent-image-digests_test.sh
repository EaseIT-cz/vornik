#!/usr/bin/env bash
# shellcheck disable=SC2015 # ok/bad always return 0, so A && ok || bad is if-then-else here
# Tests for scripts/release-image-digests.sh and scripts/agent-image-digests.sh
# (GitHub #1099, enterprise packaging design, amendment 2026-12-13, P5). The
# release signs the agent image's digests per architecture, read back from the
# registry once the CE workflow has pushed the tag. skopeo is stubbed on PATH.
#
# Run: bash scripts/agent-image-digests_test.sh
set -u

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pass=0; fail=0
ok()  { pass=$((pass+1)); echo "PASS: $1"; }
bad() { fail=$((fail+1)); echo "FAIL: $1" >&2; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
AMD_HEX=4444444444444444444444444444444444444444444444444444444444444444
ARM_HEX=5555555555555555555555555555555555555555555555555555555555555555
FULL='{"manifests":[{"digest":"sha256:'$AMD_HEX'","platform":{"os":"linux","architecture":"amd64"}},{"digest":"sha256:'$ARM_HEX'","platform":{"os":"linux","architecture":"arm64"}}]}'
AMD_ONLY='{"manifests":[{"digest":"sha256:'$AMD_HEX'","platform":{"os":"linux","architecture":"amd64"}}]}'

# The stub registry answers "not found" for the first STUB_MISSING calls, then
# STUB_BODY (default: both platforms). It counts calls in $STUB_COUNT.
cat > "$TMP/bin/skopeo" <<'EOF'
#!/usr/bin/env bash
echo "skopeo $*" >> "$STUB_LOG"
n=$(( $(cat "$STUB_COUNT" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$STUB_COUNT"
if [ "$n" -le "${STUB_MISSING:-0}" ]; then echo "manifest unknown" >&2; exit 1; fi
printf '%s' "${STUB_BODY}"
EOF
chmod +x "$TMP/bin/skopeo"
LIST_HEX=$(printf '%s' "$FULL" | sha256sum | cut -d' ' -f1)

reset() { : > "$TMP/log"; rm -f "$TMP/count"; }
digests() { # ref tag name
  reset
  STUB_LOG="$TMP/log" STUB_COUNT="$TMP/count" STUB_BODY="${BODY:-$FULL}" PATH="$TMP/bin:$PATH" \
    bash "$HERE/release-image-digests.sh" "$@" > "$TMP/out" 2> "$TMP/err"; rc=$?
}
agent() { # tag
  reset
  STUB_LOG="$TMP/log" STUB_COUNT="$TMP/count" STUB_BODY="${BODY:-$FULL}" PATH="$TMP/bin:$PATH" \
    AGENT_DIGESTS_POLL_SECONDS=0 AGENT_DIGESTS_DEADLINE_SECONDS="${DEADLINE:-30}" \
    bash "$HERE/agent-image-digests.sh" "$@" > "$TMP/out" 2> "$TMP/err"; rc=$?
}

# release-image-digests.sh: the shared read-back.
digests ghcr.io/easeit-cz/vornik-agent:2026.12.3 2026.12.3 vornik-agent
[ "$rc" = 0 ] && ok "a full list reads back" || bad "read-back failed: $(cat "$TMP/err")"
grep -q "skopeo inspect --raw docker://ghcr.io/easeit-cz/vornik-agent:2026.12.3" "$TMP/log" && ok "read from the registry" || bad "no registry read"
[ "$(cat "$TMP/out")" = "$LIST_HEX  vornik-agent@2026.12.3
$AMD_HEX  vornik-agent@2026.12.3/linux-amd64
$ARM_HEX  vornik-agent@2026.12.3/linux-arm64" ] && ok "the three lines, in the scraper file's format" || bad "lines: $(cat "$TMP/out")"
BODY="$AMD_ONLY" digests ghcr.io/easeit-cz/vornik-agent:2026.12.3 2026.12.3 vornik-agent
[ "$rc" != 0 ] && grep -q arm64 "$TMP/err" && [ ! -s "$TMP/out" ] && ok "a missing platform fails and prints nothing" || bad "missing arm64: rc=$rc out=$(cat "$TMP/out")"
digests ghcr.io/easeit-cz/vornik-agent:2026.12.3 2026.12.3
[ "$rc" = 2 ] && ok "missing arguments are a usage error" || bad "usage: rc=$rc"

# agent-image-digests.sh: waits for the CE-built image, then reads it back.
STUB_MISSING=2 agent 2026.12.3
[ "$rc" = 0 ] && ok "it waits until the image exists" || bad "wait failed: rc=$rc $(cat "$TMP/err")"
[ "$(cat "$TMP/count")" -ge 3 ] && ok "it polled until the tag appeared" || bad "polls: $(cat "$TMP/count")"
grep -qx "$ARM_HEX  vornik-agent@2026.12.3/linux-arm64" "$TMP/out" && ok "the agent lines are the registry's" || bad "agent lines: $(cat "$TMP/out")"
BODY="$AMD_ONLY" DEADLINE=0 agent 2026.12.3
[ "$rc" != 0 ] && [ ! -s "$TMP/out" ] && ok "a list that never completes signs nothing" || bad "incomplete list: rc=$rc"
STUB_MISSING=1000 DEADLINE=0 agent 2026.12.3
[ "$rc" != 0 ] && [ ! -s "$TMP/out" ] && grep -q "ghcr.io/easeit-cz/vornik-agent:2026.12.3" "$TMP/err" && grep -q "nothing signed" "$TMP/err" \
  && ok "a timeout fails, names the tag and signs nothing" || bad "timeout: rc=$rc err=$(cat "$TMP/err")"

# The release workflow: the job, its gate, its own key paths and cleanup.
WF="$HERE/../.github/workflows/release.yaml"
job=$(awk '/^  agent-digests:$/{f=1} f && /^  [a-z][a-z-]*:$/ && !/agent-digests/{exit} f' "$WF")
[ -n "$job" ] && ok "the agent-digests job exists" || bad "no agent-digests job"
printf '%s\n' "$job" | grep -q "needs: goreleaser" && ok "it runs after the release job" || bad "no needs: goreleaser"
printf '%s\n' "$job" | grep -q "needs.goreleaser.outputs.published != 'true'" && ok "it runs only for a release this run published (or a dispatch)" || bad "no published gate"
printf '%s\n' "$job" | grep -q 'bash scripts/agent-image-digests.sh' && ok "it reads through the script" || bad "no script call"
printf '%s\n' "$job" | grep -q 'release-image-digests.sh .*| cmp' && ok "it re-reads the tag before signing" || bad "no re-read before signing"
printf '%s\n' "$job" | grep -q -- '--detach-sign .*vornik-agent-digests.txt' && ok "it signs the file" || bad "no signature"
cleanup=$(printf '%s\n' "$job" | awk '/name: Remove the agent signing key/{f=1} f')
printf '%s\n' "$cleanup" | grep -q "if: always()" && ok "its cleanup always runs" || bad "cleanup not always()"
# shellcheck disable=SC2016 # the workflow's literal text, not an expansion
printf '%s\n' "$cleanup" | grep -q 'rm -rf "$RUNNER_TEMP/agent-gnupg" "$RUNNER_TEMP/agent-signing.asc"' && ok "its cleanup removes exactly its keyring and key file" || bad "cleanup paths"
grep -q "published: \${{ steps.preflight.outputs.published }}" "$WF" && ok "the release job exports its preflight result" || bad "no published output"

# release-audit.sh Gap 7: the signed file must equal what the tag names now.
digests ghcr.io/easeit-cz/vornik-agent:2026.12.3 2026.12.3 vornik-agent
cp "$TMP/out" "$TMP/signed.txt"
audit() { # file
  reset
  STUB_LOG="$TMP/log" STUB_COUNT="$TMP/count" STUB_BODY="${BODY:-$FULL}" PATH="$TMP/bin:$PATH" \
    bash "$HERE/release-audit.sh" --agent-digests 2026.12.3 "$1" > "$TMP/out" 2>&1; rc=$?
}
audit "$TMP/signed.txt"
[ "$rc" = 0 ] && grep -q "match the registry" "$TMP/out" && ok "the audit passes digests the tag still names" || bad "audit match: rc=$rc $(cat "$TMP/out")"
sed 's/^5555/6666/' "$TMP/signed.txt" > "$TMP/stale.txt"
audit "$TMP/stale.txt"
[ "$rc" = 1 ] && grep -q "moved after its digests were signed" "$TMP/out" && grep -q "linux-arm64" "$TMP/out" \
  && ok "the audit reports a re-pushed tag, naming the platform" || bad "audit stale: rc=$rc $(cat "$TMP/out")"
BODY="$AMD_ONLY" audit "$TMP/signed.txt"
[ "$rc" = 1 ] && grep -q "could not read" "$TMP/out" && ok "an unreadable tag is a problem, not a pass" || bad "audit unreadable: rc=$rc $(cat "$TMP/out")"

echo "agent-image-digests_test: $pass passed, $fail failed"
[ "$fail" = 0 ]
