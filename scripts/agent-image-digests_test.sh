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

# The tests set REGISTRY_AUTH_FILE themselves where they need one (#1116).
unset REGISTRY_AUTH_FILE
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
mkdir -p "$TMP/bin"
AMD_HEX=4444444444444444444444444444444444444444444444444444444444444444
ARM_HEX=5555555555555555555555555555555555555555555555555555555555555555
FULL='{"manifests":[{"digest":"sha256:'$AMD_HEX'","platform":{"os":"linux","architecture":"amd64"}},{"digest":"sha256:'$ARM_HEX'","platform":{"os":"linux","architecture":"arm64"}}]}'
AMD_ONLY='{"manifests":[{"digest":"sha256:'$AMD_HEX'","platform":{"os":"linux","architecture":"amd64"}}]}'

# The stub registry answers "not found" for the first STUB_MISSING calls, then
# STUB_BODY (default: both platforms). It counts calls in $STUB_COUNT.
# Like the 2026.12.3 release runner (#1116), the stub refuses to read when
# REGISTRY_AUTH_FILE is unset or unreadable: skopeo's default auth file there
# was unreadable, and skopeo stops before an anonymous read.
cat > "$TMP/bin/skopeo" <<'EOF'
#!/usr/bin/env bash
echo "skopeo $*" >> "$STUB_LOG"
echo "auth=${REGISTRY_AUTH_FILE:-} content=$(cat "${REGISTRY_AUTH_FILE:-/nonexistent}" 2>/dev/null)" >> "$STUB_LOG"
if [ -z "${REGISTRY_AUTH_FILE:-}" ] || [ ! -r "$REGISTRY_AUTH_FILE" ]; then
  echo 'reading JSON file "/run/containers/1003/auth.json": open /run/containers/1003/auth.json: permission denied' >&2; exit 1
fi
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

# #1116: the 2026.12.3 job failed every read on the runner's unreadable
# default auth file. With REGISTRY_AUTH_FILE unset, the read-back uses an
# empty auth file of its own (an anonymous read of a public image).
digests ghcr.io/easeit-cz/vornik-agent:2026.12.3 2026.12.3 vornik-agent
[ "$rc" = 0 ] && grep -q '^auth=/.* content={"auths":{}}$' "$TMP/log" && ok "#1116: an unset REGISTRY_AUTH_FILE reads anonymously" || bad "#1116 anonymous read: rc=$rc log=$(cat "$TMP/log") err=$(cat "$TMP/err")"
auth_used=$(sed -n 's/^auth=\([^ ]*\) .*/\1/p' "$TMP/log" | head -1)
[ -n "$auth_used" ] && [ ! -e "$auth_used" ] && ok "#1116: its own auth file is removed afterwards" || bad "#1116 auth file left: $auth_used"
echo '{"auths":{}}' > "$TMP/caller-auth.json"
REGISTRY_AUTH_FILE="$TMP/caller-auth.json" digests ghcr.io/easeit-cz/vornik-agent:2026.12.3 2026.12.3 vornik-agent
[ "$rc" = 0 ] && grep -q "^auth=$TMP/caller-auth.json " "$TMP/log" && ok "#1116: a caller's REGISTRY_AUTH_FILE is kept" || bad "#1116 caller auth: $(cat "$TMP/log")"
# A caller's file that cannot be read is kept and fails loudly, never
# replaced. A path that does not exist is unreadable for every user,
# root included, so this runs on any runner (review 21a5).
REGISTRY_AUTH_FILE="$TMP/no-such-dir/auth.json" digests ghcr.io/easeit-cz/vornik-agent:2026.12.3 2026.12.3 vornik-agent
[ "$rc" != 0 ] && [ ! -s "$TMP/out" ] && grep -q "permission denied" "$TMP/err" && grep -q "^auth=$TMP/no-such-dir/auth.json " "$TMP/log" \
  && ok "#1116: an unreadable caller's REGISTRY_AUTH_FILE is kept and fails loudly" || bad "#1116 unreadable caller file: rc=$rc out=$(cat "$TMP/out") log=$(cat "$TMP/log")"

# agent-digests-tag.sh: the tag the job signs, resolved and validated (#1116).
tagof() { # AGENT_TAG GITHUB_REF_NAME
  AGENT_TAG="$1" GITHUB_REF_NAME="$2" bash "$HERE/agent-digests-tag.sh" > "$TMP/out" 2> "$TMP/err"; rc=$?
}
tagof 2026.12.3 main
[ "$rc" = 0 ] && [ "$(cat "$TMP/out")" = 2026.12.3 ] && ok "#1116: a dispatch from main signs the named tag" || bad "#1116 named tag: rc=$rc $(cat "$TMP/out")"
tagof "" 2026.12.4
[ "$rc" = 0 ] && [ "$(cat "$TMP/out")" = 2026.12.4 ] && ok "#1116: a tag push signs its own tag" || bad "#1116 ref tag: rc=$rc $(cat "$TMP/out")"
tagof "" v2026.12.4
[ "$rc" = 0 ] && [ "$(cat "$TMP/out")" = 2026.12.4 ] && ok "#1116: a v-prefixed ref loses the v" || bad "#1116 v tag: rc=$rc $(cat "$TMP/out")"
# shellcheck disable=SC2016 # '$(id)' is a literal input the script must refuse
for bad_tag in "" main "2026.12.3; echo pwned" '$(id)' "2026.12.3
X=1" "2026.12" "2026.12.3-rc1" "../2026.12.3" "refs/tags/2026.12.3"; do
  tagof "$bad_tag" main
  [ "$rc" != 0 ] && [ ! -s "$TMP/out" ] && grep -q "not a release tag" "$TMP/err" && ok "#1116: refuses tag $(printf '%q' "$bad_tag")" || bad "#1116 accepted tag $(printf '%q' "$bad_tag"): $(cat "$TMP/out")"
done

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
# #1116: a dispatch from main names the release to sign, so a fixed main can
# sign an earlier tag; the tag reaches the shell only through the environment
# and is validated.
sed -n '/^  workflow_dispatch:/,/^permissions:/p' "$WF" | grep -q '^      tag:$' && ok "#1116: the dispatch takes a tag input" || bad "#1116 no tag input"
# shellcheck disable=SC2016 # the workflow's literal text
printf '%s\n' "$job" | grep -q 'AGENT_TAG: ${{ inputs.tag }}' && ok "#1116: the tag reaches the job through the environment" || bad "#1116 no AGENT_TAG env"
# shellcheck disable=SC2016 # the workflow's literal text, not an expansion
printf '%s\n' "$job" | grep -q 'tag="$(bash scripts/agent-digests-tag.sh)"' && ok "#1116: the job resolves the tag through agent-digests-tag.sh" || bad "#1116 no agent-digests-tag.sh call"
# shellcheck disable=SC2016 # the workflow's literal text, not an expansion
[ "$(grep -cF '${{ inputs.tag' "$WF")" = 1 ] && ok "#1116: inputs.tag appears once in the workflow, as the job's AGENT_TAG" || bad "#1116 inputs.tag used elsewhere"
# The wait step resolves the tag before any use of it (review 21a5).
# shellcheck disable=SC2016 # the patterns match the workflow's literal $tag
{
step=$(printf '%s\n' "$job" | awk '/name: Wait for the agent image/{f=1} f && /name: Sign and attach/{exit} f')
first_use=$(printf '%s\n' "$step" | grep -n '\$tag' | grep -v 'tag="\$(bash scripts/agent-digests-tag.sh)"' | head -1 | cut -d: -f1)
resolve=$(printf '%s\n' "$step" | grep -n 'tag="\$(bash scripts/agent-digests-tag.sh)"' | cut -d: -f1)
[ -n "$resolve" ] && [ -n "$first_use" ] && [ "$resolve" -lt "$first_use" ] && ok "#1116: the step resolves the tag before its first use" || bad "#1116 tag used before it is resolved: resolve=$resolve first_use=$first_use"
}
# shellcheck disable=SC2016 # the workflow's literal text, not an expansion
printf '%s\n' "$job" | grep -qF 'gh release upload "$tag"' && ok "#1116: it uploads to the named release" || bad "#1116 upload target"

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
