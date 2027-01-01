#!/usr/bin/env bash
#
# release-audit_test.sh — the audit must report failure AND exit non-zero, and
# report success AND exit zero.
#
# The regression of record: the first version printed "All audited releases
# produced what they promised" and exited 1, because `note`'s trailing
# `[ -n "$GITHUB_STEP_SUMMARY" ] && printf ...` is FALSE outside Actions and
# became the function's — and so the script's — status. A control that reports
# success while exiting failure is the tenet-4 failure in its purest form, and
# it was in the script written to catch exactly that class. Caught by reading
# the exit code directly rather than trusting the message.
set -uo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
AUDIT="$HERE/release-audit.sh"
fails=0
pass() { echo "ok   - $1"; }
fail() { echo "FAIL - $1"; fails=$((fails+1)); }

# The publish token's expiry (EaseIT-cz migration plan T6.6, review 1c96 M3).
# GitHub does not expose a fine-grained PAT's expiry to Actions, so it lives in
# the CE_PUBLISH_TOKEN_EXPIRES repository variable; nothing binds that to the
# real token, so missing, empty or unparseable must FAIL, never pass quietly.
# "Today" is injected, so these cases are deterministic and need no network.
token_case() {
	local name="$1" expires="$2" want="$3" out rc
	if [ "$expires" = "<unset>" ]; then
		out="$(env -u CE_PUBLISH_TOKEN_EXPIRES RELEASE_AUDIT_TODAY=2026-10-02 "$AUDIT" --check-token 2>&1)"; rc=$?
	else
		out="$(CE_PUBLISH_TOKEN_EXPIRES="$expires" RELEASE_AUDIT_TODAY=2026-10-02 "$AUDIT" --check-token 2>&1)"; rc=$?
	fi
	if [ "$rc" -eq "$want" ]; then pass "$name"; else fail "$name (exit $rc, want $want): $out"; fi
}
token_case "45 days left passes" 2026-11-16 0
token_case "30 days left fails" 2026-11-01 1
token_case "an expired token fails" 2026-09-30 1
token_case "an unset expiry variable fails" "<unset>" 1
token_case "an empty expiry variable fails" "" 1
token_case "an unparseable expiry fails" 2026-13-01 1

# --image-record (GitHub #1246): the image record inside the package and the
# signed digests describe one release. The packages are real .deb archives; the
# 2026.12.7 record and digests are the ones that release shipped. Its tag is
# written as 2026.12.8 here, because the check starts there.
irtmp="$(mktemp -d)"
trap 'rm -rf "$irtmp"' EXIT
mkdir -p "$irtmp/bin"
cat > "$irtmp/bin/skopeo" <<'STUB'
#!/usr/bin/env bash
[ -r "${REGISTRY_AUTH_FILE:-}" ] || { echo "auth.json: permission denied" >&2; exit 1; }
[ "$1 $2" = "inspect --config" ] || exit 1
[ -n "${STUB_LABEL:-}" ] || exit 1
printf '{"config":{"Labels":{"org.opencontainers.image.version":"%s"}}}' "$STUB_LABEL"
STUB
chmod +x "$irtmp/bin/skopeo"
make_deb() { # <file> <record json, or empty for a package without one>
	local root; root="$(mktemp -d "$irtmp/root.XXXX")"
	mkdir -p "$root/usr/share/vornik-enterprise"
	[ -z "$2" ] || printf '%s' "$2" > "$root/usr/share/vornik-enterprise/images.json"
	tar -C "$root" -czf "$root/data.tar.gz" ./usr
	printf '2.0\n' > "$root/debian-binary"
	rm -f "$1"
	(cd "$root" && ar rc "$1" debian-binary data.tar.gz)
}
sha=2bcafeef2b0bc8dbf6214a89a52aa277d5b50c01
agent=ghcr.io/easeit-cz/vornik-agent:latest
amd=dc806d8eaca7fde4ffd70a01997faecc5bcbfd8174dc0e92661bd3e7cdf95ade
arm=c6979e0c10812abcd6e0405e72786a395190a03c5b485c67fe8cbfcf82676c62
make_deb "$irtmp/right.deb" '{"version":2,"count":1,"record_source":"release","release":"2026.12.8","images":[{"tag":"'$agent'","source_commit":"'$sha'"}]}'
make_deb "$irtmp/other.deb" '{"version":2,"count":1,"record_source":"release","release":"2026.12.9-next","images":[{"tag":"'$agent'","source_commit":"'$sha'"}]}'
make_deb "$irtmp/shipped.deb" '{"version":2,"count":1,"record_source":"registry","images":[{"tag":"'$agent'","digests":{"amd64":"sha256:2e519f4de631f03c3fd75726ffb0e952422522f759ca529eda49215519a80811","arm64":"sha256:9761704b7c6559686225585a02de913ae114d134dbd3320dafa6e57c30132dcd"},"source_commit":"'$sha'"}]}'
make_deb "$irtmp/empty.deb" '{"version":2,"count":0,"record_source":"release","release":"2026.12.8","images":[]}'
make_deb "$irtmp/source.deb" '{"version":2,"count":1,"record_source":"registry","release":"2026.12.8","images":[{"tag":"'$agent'","source_commit":"'$sha'"}]}'
make_deb "$irtmp/broken.deb" '{"version":2,'
make_deb "$irtmp/none.deb" ''
echo "not a package" > "$irtmp/garbage.deb"
printf '%s  vornik-agent@2026.12.8\n%s  vornik-agent@2026.12.8/linux-amd64\n%s  vornik-agent@2026.12.8/linux-arm64\n' \
	1461b7e740b33e5a81166ddc782b3a28ec41ed266dc2fedf68a6326d91e1663e "$amd" "$arm" > "$irtmp/signed.txt"
sed '/linux-arm64/d' "$irtmp/signed.txt" > "$irtmp/amd-only.txt"
record_case() { # <name> <want rc> <label> <want text> <args...>
	local name="$1" want="$2" label="$3" text="$4" out rc; shift 4
	out="$(env -u REGISTRY_AUTH_FILE STUB_LABEL="$label" PATH="$irtmp/bin:$PATH" "$AUDIT" --image-record "$@" 2>&1)"; rc=$?
	if [ "$rc" -eq "$want" ] && grep -qF -- "$text" <<<"$out"; then pass "#1246: $name"; else fail "#1246: $name (exit $rc, want $want and '$text'): $out"; fi
}
record_case "a package that names its release passes before publication" 0 "" "names \`2026.12.8\`" 2026.12.8 "$irtmp/right.deb"
record_case "the package and the signed digests agree" 0 2026.12.8 "so do both signed images" 2026.12.8 "$irtmp/right.deb" "$irtmp/signed.txt"
record_case "the 2026.12.7 record is stopped before publication" 1 "" "which the package cannot know" 2026.12.8 "$irtmp/shipped.deb"
record_case "the 2026.12.7 record differs from the signed amd64 image" 1 2026.12.8 "for linux-amd64, the signed digests name sha256:$amd" 2026.12.8 "$irtmp/shipped.deb" "$irtmp/signed.txt"
record_case "the 2026.12.7 record differs from the signed arm64 image" 1 2026.12.8 "for linux-arm64, the signed digests name sha256:$arm" 2026.12.8 "$irtmp/shipped.deb" "$irtmp/signed.txt"
record_case "a package that names another release fails" 1 2026.12.8 "names release '2026.12.9-next', not '2026.12.8'" 2026.12.8 "$irtmp/other.deb" "$irtmp/signed.txt"
record_case "a signed image labelled as a development build fails" 1 main-3d9292d6ac57 "labelled version 'main-3d9292d6ac57'" 2026.12.8 "$irtmp/right.deb" "$irtmp/signed.txt"
record_case "a label that cannot be read fails" 1 "" "could not read the version label" 2026.12.8 "$irtmp/right.deb" "$irtmp/signed.txt"
record_case "a signed list without arm64 fails" 1 2026.12.8 "name no linux-arm64 image" 2026.12.8 "$irtmp/right.deb" "$irtmp/amd-only.txt"
record_case "an unreadable signed file fails" 1 2026.12.8 "could not check the image record" 2026.12.8 "$irtmp/right.deb" "$irtmp/no-such-file"
record_case "a record that does not list the agent image fails" 1 "" "does not list the agent image" 2026.12.8 "$irtmp/empty.deb"
record_case "a record of another source fails: no host would load it" 1 "" "has record_source 'registry'" 2026.12.8 "$irtmp/source.deb"
record_case "a record that is not JSON fails" 1 "" "could not check the image record" 2026.12.8 "$irtmp/broken.deb"
record_case "a package without a record fails" 1 "" "could not read the image record" 2026.12.8 "$irtmp/none.deb"
record_case "a file that is no package fails" 1 "" "could not read the image record" 2026.12.8 "$irtmp/garbage.deb"
record_case "an empty tag is refused, not reported as an earlier release" 2 "" "not a release tag" "" "$irtmp/right.deb"
record_case "an earlier release is reported as not checked" 0 "" "NOT CHECKED" 2026.12.7 "$irtmp/shipped.deb"

# --public-digests (GitHub #1291): installations read the signed file from the
# Community release, so it must be there and be the same file.
cat > "$irtmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
while [ "$#" -gt 0 ]; do [ "$1" = -D ] && dir="$2"; shift; done
[ -n "${STUB_PUBLIC:-}" ] || exit 1
cp "$STUB_PUBLIC"/vornik-agent-digests.txt* "$dir"/
STUB
chmod +x "$irtmp/bin/gh"
mkdir -p "$irtmp/ee" "$irtmp/ce-same" "$irtmp/ce-other"
for d in ee ce-same ce-other; do cp "$irtmp/signed.txt" "$irtmp/$d/vornik-agent-digests.txt"; echo sig > "$irtmp/$d/vornik-agent-digests.txt.asc"; done
echo other > "$irtmp/ce-other/vornik-agent-digests.txt.asc"
public_case() { # <name> <want rc> <public dir or empty> <want text> <tag>
	local out rc
	out="$(STUB_PUBLIC="$3" PATH="$irtmp/bin:$PATH" "$AUDIT" --public-digests "$5" "$irtmp/ee" 2>&1)"; rc=$?
	if [ "$rc" -eq "$2" ] && grep -qF -- "$4" <<<"$out"; then pass "#1291: $1"; else fail "#1291: $1 (exit $rc, want $2 and '$4'): $out"; fi
}
public_case "the same file on both releases passes" 0 "$irtmp/ce-same" "carries the same" 2027.1.0
public_case "a Community release without the file fails" 1 "" "no installation can update" 2027.1.0
public_case "another file on the Community release fails" 1 "$irtmp/ce-other" "differs between" 2027.1.0
public_case "an earlier release is not asked for it" 0 "" "" 2026.12.7

# --digests-signature: until 2026-12-25 the audit asked only that the signature
# file was there. The two signed pairs are real releases'.
# Found at: review. Regression test at: unit (the real script, key and files).
# Lower because: a wrongly signed release cannot be published for a test.
signature_case() { # <name> <want rc> <text file> <signature file> <want text>
	local out rc dir; dir="$(mktemp -d "$irtmp/sig.XXXX")"
	cp "$3" "$dir/vornik-agent-digests.txt"; cp "$4" "$dir/vornik-agent-digests.txt.asc"
	out="$(PATH="${SIG_PATH:-$PATH}" "$BASH" "$AUDIT" --digests-signature 2026.12.7 "$dir" 2>&1)"; rc=$?
	if [ "$rc" -eq "$2" ] && grep -qF -- "$5" <<<"$out"; then pass "digest signature: $1"; else fail "digest signature: $1 (exit $rc, want $2 and '$5'): $out"; fi
}
signed="$HERE/../internal/agentimage/testdata"
signature_case "a release's own file passes" 0 "$signed/2026.12.7.txt" "$signed/2026.12.7.txt.asc" "signed by the release key"
signature_case "the signature of another release fails" 1 "$signed/2026.12.7.txt" "$signed/2026.12.6.txt.asc" "NOT the release key's"
sed 's/^./0/' "$signed/2026.12.7.txt" > "$irtmp/changed.txt"; echo x >> "$irtmp/changed.txt"
signature_case "a changed file fails" 1 "$irtmp/changed.txt" "$signed/2026.12.7.txt.asc" "NOT the release key's"
echo "no signature" > "$irtmp/garbage.asc"
signature_case "a file that is no signature fails" 1 "$signed/2026.12.7.txt" "$irtmp/garbage.asc" "NOT the release key's"
other="$(mktemp -d "$irtmp/gnupg.XXXX")"
if gpg --homedir "$other" --batch --passphrase '' --quick-generate-key other@example.invalid default default never >/dev/null 2>&1 &&
	gpg --homedir "$other" --batch --armor --output "$irtmp/other.asc" --detach-sign "$signed/2026.12.7.txt" 2>/dev/null; then
	signature_case "a valid signature of another key fails" 1 "$signed/2026.12.7.txt" "$irtmp/other.asc" "NOT the release key's"
else
	fail "digest signature: could not make another key, so that case was not examined"
fi
gpgconf --homedir "$other" --kill gpg-agent 2>/dev/null || true
mkdir -p "$irtmp/nogpg"
for tool in dirname mktemp tail rm; do ln -s "$(command -v "$tool")" "$irtmp/nogpg/$tool"; done
SIG_PATH="$irtmp/nogpg" signature_case "without gpg it is a problem, not a pass" 1 "$signed/2026.12.7.txt" "$signed/2026.12.7.txt.asc" "could NOT CHECK"
# The audit of a release, with stand-ins for GitHub: a bad signature is one of
# the problems that it counts and prints in bold.
audit_dir="$irtmp/audited"; mkdir -p "$audit_dir" "$irtmp/auditbin"
cat > "$irtmp/auditbin/gh" <<'STUB'
#!/usr/bin/env bash
case "$1 $2" in
  "release list") echo 2026.12.7; exit 0 ;;
  "release download") ;;
  *) exit 1 ;;
esac
while [ "$#" -gt 0 ]; do [ "$1" = -D ] && dir="$2"; shift; done
cp "$STUB_PAIR"/vornik-agent-digests.txt* "$dir"/
STUB
printf '#!/bin/sh\nexit 1\n' > "$irtmp/auditbin/curl"; cp "$irtmp/auditbin/curl" "$irtmp/auditbin/skopeo"
printf '#!/bin/sh\n' > "$irtmp/auditbin/sleep"
chmod +x "$irtmp/auditbin/"*
cp "$signed/2026.12.7.txt" "$audit_dir/vornik-agent-digests.txt"
for release in 2026.12.7 2026.12.6; do
	cp "$signed/$release.txt.asc" "$audit_dir/vornik-agent-digests.txt.asc"
	want="- the agent digests of \`2026.12.7\` are signed"; [ "$release" = 2026.12.7 ] || want="- **the signature of \`2026.12.7\`'s agent digests is NOT"
	out="$(STUB_PAIR="$audit_dir" PATH="$irtmp/auditbin:$PATH" "$AUDIT" 1 2>&1)"; rc=$?
	if [ "$rc" -eq 1 ] && grep -qF -- "$want" <<<"$out"; then pass "digest signature: the audit of a release checks it (signature of $release)"
	else fail "digest signature: the audit with the signature of $release: exit $rc, want 1 and '$want': $out"; fi
done

# The release workflow runs it before the draft is published, and after the
# digests are attached.
WF="$HERE/../.github/workflows/release.yaml"
if [ -f "$WF" ]; then
	line_of() { WANT="$1" awk 'index($0, ENVIRON["WANT"]) { print NR; exit }' "$WF"; }
	before="$(line_of 'name: The packaged image record names this release')"
	published="$(line_of '--draft=false')"
	# shellcheck disable=SC2016 # the workflow's literal text, not an expansion
	attached="$(line_of 'gh release upload "$tag" "$f" "$f.asc"')"
	after="$(line_of 'name: The package and the signed digests name one release')"
	if [ -n "$before" ] && [ -n "$published" ] && [ "$before" -lt "$published" ]; then pass "#1246: the record is checked before the draft is published"
	else fail "#1246: no record check before publication (check at '$before', publication at '$published')"; fi
	if [ -n "$attached" ] && [ -n "$after" ] && [ "$attached" -lt "$after" ]; then pass "#1246: the record is compared after the digests are attached"
	else fail "#1246: no comparison after the digests (attached at '$attached', comparison at '$after')"; fi
fi

# Under CI=true a missing gh FAILS (operator decision 2026-10-14, #334 item 6): a gate that skips
# on a missing tool in CI reports clean about what it never examined. Outside
# CI it stays a SKIP. An unauthenticated gh stays a SKIP everywhere: the CI step
# that runs this suite has no token (CI pipeline design, amendment 2026-10-14).
# A skip covers the live audit below, never a case above that already failed:
# until #1246 the skip exited 0 whatever had failed before it.
skip_live() {
	if [ "$fails" -ne 0 ]; then echo "release-audit_test: $fails case(s) FAILED before the live audit"; exit 1; fi
	echo "SKIP: release-audit_test: $1"; exit 0
}
if ! command -v gh >/dev/null 2>&1; then
	if [ "${CI:-}" = true ]; then echo "release-audit_test: FAIL — gh is not on PATH and CI=true; in CI a missing tool is a failure, not a skip"; exit 1; fi
	skip_live "gh is not on PATH (outside CI a missing tool is a skip)"
fi
gh auth status >/dev/null 2>&1 || skip_live "gh is not authenticated (no token reaches this suite)"

# The happy path must exit 0. Guard against the exact inversion above.
out="$("$AUDIT" 1 2>&1)"; rc=$?
if grep -q 'produced what they promised' <<<"$out"; then
	if [ "$rc" -eq 0 ]; then
		pass "a clean audit reports success AND exits 0"
	else
		fail "a clean audit printed success but exited $rc — the 2026-09-22 inversion is back"
	fi
else
	# A genuinely failing audit is a legitimate outcome here (something really
	# is missing); it must then be non-zero.
	if [ "$rc" -ne 0 ]; then
		pass "a failing audit exits non-zero (exit $rc)"
	else
		fail "audit reported problems but exited 0"
	fi
fi

# A missing artifact must be BOTH reported and fatal.
#
# COUNT=2, and the 2 is load-bearing. The audit sweeps from the newest release
# backwards, and on a release day the newest one's image build is still running
# — which the audit now correctly reports as PENDING rather than missing. With
# count=1 this case therefore tested the pending path while claiming to test
# the missing one, and it failed the moment that distinction was added
# (2026-09-23, during the 2026.9.6 release itself). Two releases means at least
# one has a settled build whatever day this runs.
out="$(RELEASE_AUDIT_IMAGE=ghcr.io/easeit-cz/definitely-not-an-image "$AUDIT" 2 2>&1)"; rc=$?
if [ "$rc" -ne 0 ] && grep -q 'NO agent image' <<<"$out"; then
	pass "a missing agent image is reported and fatal"
else
	fail "missing agent image should report and exit non-zero (rc=$rc); got: $out"
fi

# ...and PENDING is reported WITHOUT counting as a problem. Only assertable
# while a build is actually in flight, so it self-skips rather than pretending.
out="$("$AUDIT" 2 2>&1)"
if grep -q 'PENDING — publish-agent-image is still running' <<<"$out"; then
	if grep -q '\*\*.*PENDING' <<<"$out"; then
		fail "a pending image was counted as a problem; it is nothing for an operator to do yet"
	else
		pass "an in-flight image build is reported as PENDING and is not a problem"
	fi
else
	echo "skip - no image build in flight; the PENDING path is not exercisable right now"
fi

# --ce-prs (GitHub #840): community PRs waiting on a maintainer, and PRs a
# sync shipped but nobody closed. A stub gh answers; "today" is injected.
cetmp="$(mktemp -d)"
mkdir -p "$cetmp/bin"
cat > "$cetmp/bin/gh" <<'STUB'
#!/usr/bin/env bash
case "$*" in
  "pr list "*) printf '1\t2026-11-01T10:00:00Z\n2\t2026-11-16T10:00:00Z\n3\t2026-11-09T10:00:00Z\n4\t2026-11-01T10:00:00Z\n' ;;
  "api repos/EaseIT-cz/vornik/commits"*) printf 'sync: export CE\n\nSource-Commit: abc\nCE-PR-Shipped: EaseIT-cz/vornik#4\n' ;;
  "api repos/EaseIT-cz/vornik/issues/1/comments"*) echo MEMBER ;;
  "api repos/EaseIT-cz/vornik/issues/"*) echo NONE ;;
  "api repos/EaseIT-cz/vornik/pulls/"*"/reviews"*) : ;;
  *) exit 1 ;;
esac
STUB
chmod +x "$cetmp/bin/gh"
out="$(PATH="$cetmp/bin:$PATH" RELEASE_AUDIT_TODAY=2026-11-19 "$AUDIT" --ce-prs 2>&1)"; rc=$?
if [ "$rc" = 0 ] && grep -q '#3 has waited 10 days' <<<"$out" && ! grep -q '#1 has waited\|#2 has waited' <<<"$out" \
	&& grep -q '#4 was shipped by a CE sync but is still open' <<<"$out" && grep -q 'examined 4 open' <<<"$out"; then
	pass "--ce-prs lists the unanswered PR over 7 days and the shipped-but-open one, and fails nothing"
else fail "--ce-prs: rc=$rc $out"; fi
rm -rf "$cetmp"

echo ""
if [ "$fails" -eq 0 ]; then echo "release-audit_test: ALL PASS"; exit 0; fi
echo "release-audit_test: $fails case(s) failed"; exit 1
