#!/usr/bin/env bash
# shellcheck disable=SC2015  # pass/fail never fail, so `A && pass || fail` is an if-then-else here
# Tests for scripts/check-release-notes-sections.sh. Two concerns, merged
# 2026-10-14 when both landed in one file:
#
# 1. The gate must not pass by examining nothing. #334 item 6, audit
#    2026-10-12: a missing notes directory printed "nothing to check" and an
#    empty one "OK — 0 release(s)", both exit 0.
# 2. The draft-marker rule. Incident (lead audit, 2026-10-14): the public
#    2026.10.5 section still said "Draft: not yet released." after the tag,
#    and publish-release.yml copied it verbatim into the live GitHub release
#    body. Packaging design, "Note 2026-10-14 — a draft marker never reaches
#    a release body".
#
# Drives the real script against fixture trees (it takes the notes dir and
# the index as args).
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/check-release-notes-sections.sh"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

fails=0
pass() { printf 'ok   - %s\n' "$1"; }
fail() { printf 'FAIL - %s\n' "$1"; fails=$((fails + 1)); }

# --- 1. examined-nothing (#334 item 6) ---
mkdir -p "$tmp/n6/notes" "$tmp/n6/empty"
printf '# Release Notes\n\n## 2026.9.1\n\n- a change\n' >"$tmp/n6/index.md"
printf 'notes\n' >"$tmp/n6/notes/2026.9.1.md"

out="$(bash "$script" "$tmp/n6/notes" "$tmp/n6/index.md" 2>&1)"; rc=$?
[ "$rc" -eq 0 ] && grep -q 'OK — 1 release(s)' <<<"$out" && pass "a covered release passes and is counted" || fail "covered: rc=$rc $out"
out="$(bash "$script" "$tmp/n6/missing" "$tmp/n6/index.md" 2>&1)"; rc=$?
[ "$rc" -ne 0 ] && pass "a missing notes directory fails" || fail "missing dir must fail: rc=$rc $out"
out="$(bash "$script" "$tmp/n6/empty" "$tmp/n6/index.md" 2>&1)"; rc=$?
[ "$rc" -ne 0 ] && grep -q 'examined 0' <<<"$out" && pass "an empty notes directory fails, naming 0" || fail "empty dir must fail: rc=$rc $out"
printf 'notes\n' >"$tmp/n6/notes/2026.9.2.md"
out="$(bash "$script" "$tmp/n6/notes" "$tmp/n6/index.md" 2>&1)"; rc=$?
[ "$rc" -ne 0 ] && grep -q "no '## 2026.9.2' section" <<<"$out" && pass "a release with no section fails" || fail "missing section: rc=$rc $out"

# --- 2. draft marker ---
# fixture NAME RELDATE_1_1 SECTION_1_1_TEXT
fixture() {
	local d="$tmp/$1"
	mkdir -p "$d/notes"
	printf '# vornik 2026.1.0\n\n**Release date:** 2026-01-05\n' >"$d/notes/2026.1.0.md"
	printf '# vornik 2026.1.1\n\n**Release date:** %s\n' "$2" >"$d/notes/2026.1.1.md"
	{
		printf '# Release Notes\n\n'
		printf '## 2026.1.1\n\n%s\n\n- **Thing.** Changed.\n\n---\n\n' "$3"
		printf '## 2026.1.0\n\nA release.\n\n- **Other.** Fixed.\n'
	} >"$d/index.md"
	echo "$d"
}

expect() { # expect EXIT DESC ARGS...
	local want="$1" desc="$2"
	shift 2
	local out rc=0
	out="$("$script" "$@" 2>&1)" || rc=$?
	if [ "$rc" -eq "$want" ]; then
		pass "$desc"
	else
		fail "$desc (exit $rc, want $want)"
		printf '%s\n' "$out" | sed 's/^/    /'
	fi
}

d="$(fixture released-marker 2026-01-09 'A release. Draft: not yet released.')"
expect 1 "a released section carrying the draft marker is refused" "$d/notes" "$d/index.md"

d="$(fixture draft-marker 'not released (draft of 2026-01-08)' 'A release. Draft: not yet released.')"
expect 0 "an unreleased section may carry the draft marker" "$d/notes" "$d/index.md"
expect 1 "--release refuses the marker in the tag being cut" --release 2026.1.1 "$d/notes" "$d/index.md"
expect 0 "--release ignores another section's marker" --release 2026.1.0 "$d/notes" "$d/index.md"

d="$(fixture released-clean 2026-01-09 'A release.')"
expect 0 "a released section without the marker passes" "$d/notes" "$d/index.md"
expect 0 "--release passes a clean section" --release 2026.1.1 "$d/notes" "$d/index.md"

d="$(fixture released-word 2026-01-09 'Drafts of skills are reviewed; a draft pull request opens.')"
expect 0 "the word draft without the marker token passes" "$d/notes" "$d/index.md"

# --- 3. the EE notes of the tag being cut ---
# audit 2026-10-14 (#334 delta audit, W8-V): release.yaml publishes
# docs/release-notes/<tag>.md verbatim as the GitHub release body, and nothing
# refused its "> **Draft.**" banner or an undated "**Release date:** not
# released" line: 2026.10.5's EE notes still carry the banner today. --release
# refuses both for the tag being cut; other tags' notes are not its business.
d="$(fixture ee-banner 2026-01-09 'A release.')"
printf '\n> **Draft.** Nothing here is tagged or published yet.\n' >>"$d/notes/2026.1.1.md"
expect 1 "--release refuses the EE notes' draft banner" --release 2026.1.1 "$d/notes" "$d/index.md"
expect 0 "--release ignores another tag's draft banner" --release 2026.1.0 "$d/notes" "$d/index.md"

d="$(fixture ee-undated 'not released (draft of 2026-01-08)' 'A release.')"
expect 1 "--release refuses an undated EE release date" --release 2026.1.1 "$d/notes" "$d/index.md"

d="$(fixture ee-missing 2026-01-09 'A release.')"
rm "$d/notes/2026.1.1.md"
expect 1 "--release refuses a tag with no EE notes (release.yaml would publish nothing)" --release 2026.1.1 "$d/notes" "$d/index.md"

d="$(fixture ee-final 2026-01-09 'A release.')"
printf '\n> A release about drafts: drafting is reviewed.\n' >>"$d/notes/2026.1.1.md"
expect 0 "--release passes final EE notes that mention drafts in prose" --release 2026.1.1 "$d/notes" "$d/index.md"

# --- 4. the codename and its story (packaging design, Amendment 2026-11-25) ---
# From the 2026.12 line a release's public heading carries " — <Name>" and
# its section a "### The name" story of at least 60 words; --release refuses
# either missing. A 2026.11 tag is not asked for one.
story="word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word word"  # filler: the check counts words, it does not read them
# codename_fixture NAME HEADING SECTION_TEXT
codename_fixture() {
	local d="$tmp/$1"
	mkdir -p "$d/notes"
	printf '# vornik 2026.11.8\n\n**Release date:** 2026-11-28\n' >"$d/notes/2026.11.8.md"
	printf '# vornik 2026.12.1\n\n**Release date:** 2026-12-18\n' >"$d/notes/2026.12.1.md"
	{
		printf '# Release Notes\n\n'
		printf '%s\n\n%s\n\n- **Thing.** Changed.\n\n---\n\n' "$2" "$3"
		printf '## 2026.11.8\n\nA release.\n\n- **Other.** Fixed.\n'
	} >"$d/index.md"
	echo "$d"
}
d="$(codename_fixture cn-ok '## 2026.12.1 — Cifa' "A release.

### The name

$story")"
expect 0 "--release passes a titled heading with its story" --release 2026.12.1 "$d/notes" "$d/index.md"
expect 0 "--release asks no codename of a 2026.11 tag" --release 2026.11.8 "$d/notes" "$d/index.md"
d="$(codename_fixture cn-untitled '## 2026.12.1' "A release.

### The name

$story")"
expect 1 "--release refuses a heading without a codename" --release 2026.12.1 "$d/notes" "$d/index.md"
d="$(codename_fixture cn-nostory '## 2026.12.1 — Cifa' 'A release.')"
expect 1 "--release refuses a codename without its story" --release 2026.12.1 "$d/notes" "$d/index.md"
d="$(codename_fixture cn-short '## 2026.12.1 — Cifa' "A release.

### The name

Cifa was a computer.")"
expect 1 "--release refuses a story under 60 words" --release 2026.12.1 "$d/notes" "$d/index.md"
d="$(codename_fixture cn-draft '## 2026.12.1' 'A release. Draft: not yet released.')"
printf '# vornik 2026.12.1\n\n**Release date:** not released\n' >"$d/notes/2026.12.1.md"
expect 0 "a draft section is not asked for a codename outside --release" "$d/notes" "$d/index.md"

# --- 5. a stale undated release (docs-publishing design, Amendment 2026-11-25) ---
# The docs build hides a section whose EE notes are undated. A version below
# a dated one is released, so undated notes there are stale: 2026.7.7 was
# tagged on 2026-07-29 and its notes still said "unreleased".
d="$(fixture stale-undated 'unreleased (accumulating on main)' 'A release.')"
printf '# vornik 2026.1.2\n\n**Release date:** 2026-01-20\n' >"$d/notes/2026.1.2.md"
printf '## 2026.1.2\n\nLater.\n' | cat - "$d/index.md" >"$d/index2.md" && mv "$d/index2.md" "$d/index.md"
expect 1 "an undated version below a dated one is refused (the site would hide it)" "$d/notes" "$d/index.md"
d="$(fixture newest-undated 'not released (draft)' 'A release.')"
expect 0 "the newest version may be undated (it is the release in preparation)" "$d/notes" "$d/index.md"

# --- 7. older release lines are rolled up (packaging design, Amendment 2026-11-25) ---
# At most three released monthly lines keep full sections; a line in
# preparation (undated notes) does not count.
# rollup_fixture NAME MONTHS... — one released release per month, newest first
rollup_fixture() {
	local d="$tmp/$1"; shift
	mkdir -p "$d/notes"
	{
		printf '# Release Notes\n\n'
		for m in "$@"; do
			printf '# vornik 2026.%s.1\n\n**Release date:** 2026-%02d-10\n' "$m" "$m" >"$d/notes/2026.$m.1.md"
			printf '## 2026.%s.1\n\nA release.\n\n' "$m"
		done
		printf '## Earlier releases\n\n### 2026.1.x\n\n- **2026.1.1** — Old.\n'
	} >"$d/index.md"
	echo "$d"
}
d="$(rollup_fixture four-lines 9 8 7 6)"
out="$("$script" "$d/notes" "$d/index.md" 2>&1)" && rc=0 || rc=$?
if [ "$rc" -eq 1 ] && grep -q "2026.6" <<<"$out"; then pass "four released lines in full are refused, naming the oldest"; else fail "four lines: rc=$rc $out"; fi
d="$(rollup_fixture three-lines 9 8 7)"
expect 0 "three released lines in full pass" "$d/notes" "$d/index.md"
d="$(rollup_fixture draft-line 10 9 8 7)"
printf '# vornik 2026.10.1\n\n> **Draft.** Not yet released.\n' >"$d/notes/2026.10.1.md"
expect 0 "a line in preparation does not count against the three" "$d/notes" "$d/index.md"

# --- installers stamped for the newest dated release (GitHub #928) ---
# Enterprise packaging design, Amendment 2026-11-27: the 2026.11.8 tag was
# refused by the release job because its notes were dated and its installers
# still said 2026.11.7. With --installers ROOT the check refuses that state on
# the commit, before any tag.
# Found at: production (the release job's refusal; compared as e2e-lane).
# Regression test at: unit (these fixture tests). Lower because: only a tag
# push reaches the release job.
inst() { # inst ROOT PODMAN_REF MACOS_REF
	mkdir -p "$1/deployments/podman" "$1/deployments/macos"
	printf 'DEFAULT_VORNIK_REF="%s"\n' "$2" >"$1/deployments/podman/quickstart.sh"
	# shellcheck disable=SC2016  # the ${...} is literal installer text
	printf 'REF="${VORNIK_REF:-%s}"\n' "$3" >"$1/deployments/macos/install.sh"
}
d="$(fixture inst-stale 2026-01-09 'A release.')"; inst "$d/i" 2026.1.0 2026.1.0
out="$("$script" --installers "$d/i" "$d/notes" "$d/index.md" 2>&1)" && rc=0 || rc=$?
if [ "$rc" -eq 1 ] && grep -q "podman" <<<"$out" && grep -q "quickstart-stamp-ref REF=2026.1.1" <<<"$out" && grep -q "Release date" <<<"$out"; then pass "dated notes with installers on the previous release fail, naming the installer and the remedies"; else fail "stale stamp: rc=$rc $out"; fi
d="$(fixture inst-ok 2026-01-09 'A release.')"; inst "$d/i" 2026.1.1 2026.1.1
expect 0 "installers stamped for the newest dated release pass" --installers "$d/i" "$d/notes" "$d/index.md"
d="$(fixture inst-prep '' 'A release.')"; inst "$d/i" 2026.1.0 2026.1.0
expect 0 "a release in preparation (undated) leaves the installers on the newest dated one" --installers "$d/i" "$d/notes" "$d/index.md"
d="$(fixture inst-ahead '' 'A release.')"; inst "$d/i" 2026.1.1 2026.1.1
out="$("$script" --installers "$d/i" "$d/notes" "$d/index.md" 2>&1)" && rc=0 || rc=$?
if [ "$rc" -eq 1 ] && grep -qi "date" <<<"$out"; then pass "installers stamped ahead of the newest dated release fail, saying to date the notes"; else fail "stamped ahead: rc=$rc $out"; fi
d="$(fixture inst-mac 2026-01-09 'A release.')"; inst "$d/i" 2026.1.1 2026.1.0
out="$("$script" --installers "$d/i" "$d/notes" "$d/index.md" 2>&1)" && rc=0 || rc=$?
if [ "$rc" -eq 1 ] && grep -q "macos" <<<"$out" && ! grep -q "podman installer" <<<"$out"; then pass "only the installer that differs is named"; else fail "macos only: rc=$rc $out"; fi
d="$(fixture inst-rc 2026-01-09 'A release.')"; inst "$d/i" 2026.1.1 2026.1.1
printf '# vornik 2026.1.2-rc1\n\n**Release date:** 2026-01-10\n' >"$d/notes/2026.1.2-rc1.md"
printf '\n---\n\n## 2026.1.2-rc1\n\nA candidate.\n\n- **Rc.** Tried.\n' >>"$d/index.md"
out="$("$script" --installers "$d/i" "$d/notes" "$d/index.md" 2>&1)" && rc=0 || rc=$?
if ! grep -q "installer" <<<"$out" || [ "$rc" -eq 0 ]; then pass "a dated suffixed notes file is not the installers' reference"; else fail "rc file: rc=$rc $out"; fi
d="$(fixture inst-rel '' 'A release.')"; inst "$d/i" 2026.1.0 2026.1.0
out="$("$script" --release 2026.1.1 --installers "$d/i" "$d/notes" "$d/index.md" 2>&1)" && rc=0 || rc=$?
if [ "$rc" -ne 0 ] && grep -q "quickstart-stamp-ref REF=2026.1.1" <<<"$out"; then pass "--release refuses a tag whose installers are not stamped for it"; else fail "--release stamp: rc=$rc $out"; fi
mkdir -p "$tmp/inst-none/notes"
printf '# vornik 2026.1.0\n\n**Release date:** \n' >"$tmp/inst-none/notes/2026.1.0.md"
printf '# Release Notes\n\n## 2026.1.0\n\nA release.\n\n- **Thing.** Done.\n' >"$tmp/inst-none/index.md"
inst "$tmp/inst-none/i" 2025.12.1 2025.12.1
expect 0 "with no dated release the installer check is skipped" --installers "$tmp/inst-none/i" "$tmp/inst-none/notes" "$tmp/inst-none/index.md"
mkdir -p "$tmp/inst-missing"
d="$(fixture inst-missing-notes 2026-01-09 'A release.')"
expect 1 "a missing installer is an error, never a skip" --installers "$tmp/inst-missing" "$d/notes" "$d/index.md"

# --- a text GitHub would refuse as a release body (2027.1.0 rehearsal, 2026-12-27) ---
d="$(fixture long-section 2026-01-09 "$(printf 'word %.0s' $(seq 200))")"
RELEASE_BODY_MAX=900 expect 1 "a public section over the limit is refused" "$d/notes" "$d/index.md"
RELEASE_BODY_MAX=1500 expect 0 "a section under the limit passes" "$d/notes" "$d/index.md"
d="$(fixture long-notes 2026-01-09 'A release.')"
printf 'word %.0s' $(seq 200) >>"$d/notes/2026.1.1.md"
RELEASE_BODY_MAX=900 expect 1 "release notes over the limit are refused" "$d/notes" "$d/index.md"

# --- every configuration key decided before a release (#1118) ---
# With a docs-gen in the tree, --release runs `go run ./cmd/docs-gen coverage
# --release` there and refuses the release when it fails. A fake go records
# its arguments; GO_EXIT sets its exit status.
mkdir -p "$tmp/fakebin"
cat >"$tmp/fakebin/go" <<'FAKE'
#!/bin/bash
echo "$PWD|$*" >>"$FAKE_GO_LOG"
exit "${GO_EXIT:-0}"
FAKE
chmod +x "$tmp/fakebin/go"
for want in 1 0; do
	d="$(fixture cov-$want 2026-01-09 'A release.')"; inst "$d/i" 2026.1.1 2026.1.1
	mkdir -p "$d/i/cmd/docs-gen"
	log="$tmp/cov-$want.log"; : >"$log"
	out="$(PATH="$tmp/fakebin:$PATH" FAKE_GO_LOG="$log" GO_EXIT="$want" "$script" --release 2026.1.1 --installers "$d/i" "$d/notes" "$d/index.md" 2>&1)" && rc=0 || rc=$?
	ok=0
	if [ "$want" -eq 1 ] && [ "$rc" -ne 0 ]; then ok=1; fi
	if [ "$want" -eq 0 ] && [ "$rc" -eq 0 ]; then ok=1; fi
	if grep -qx "$d/i|run ./cmd/docs-gen coverage --release" "$log" && [ "$ok" -eq 1 ]; then
		pass "--release runs docs-gen coverage --release in the tree (go exit $want -> release rc $rc)"
	else
		fail "--release coverage (go exit $want): rc=$rc log=$(cat "$log") $out"
	fi
done

# --- a release is named in the benchmark history (#1589) ---
# 2026.12.3 to 2026.12.7 shipped without a measurement and without a word about
# it, though RELEASE.md asks for a row or the reason.
d="$(fixture bench 2026-01-09 'A release.')"; inst "$d/i" 2026.1.1 2026.1.1
bt=$'\x60'; h="$d/i/docs/public/benchmarks/results-history.md"; mkdir -p "${h%/*}"
printf '| %s2026.1.0%s | none | No run was taken. |\n' "$bt" "$bt" >"$h"
out="$("$script" --installers "$d/i" "$d/notes" "$d/index.md" 2>&1)" && rc=0 || rc=$?
if [ "$rc" -eq 1 ] && grep -q "2026.1.1 is not named in .*results-history.md" <<<"$out"; then pass "a dated release without a line in the benchmark history fails"; else fail "benchmark history: rc=$rc $out"; fi
expect 1 "--release refuses it too" --release 2026.1.1 --installers "$d/i" "$d/notes" "$d/index.md"
printf '| %s2026.1.1%s | none | No run was taken. |\n' "$bt" "$bt" >>"$h"
expect 0 "a line that gives the reason passes" --installers "$d/i" "$d/notes" "$d/index.md"
expect 0 "--release passes with the line" --release 2026.1.1 --installers "$d/i" "$d/notes" "$d/index.md"

if [ "$fails" -gt 0 ]; then
	echo "check-release-notes-sections_test: $fails failure(s)"
	exit 1
fi
echo "check-release-notes-sections_test: OK"
