#!/usr/bin/env bash
set -euo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# The Enterprise release path only; a CE tree (no enterprise goreleaser config)
# has nothing to test, and says so rather than passing silently (#334 item 6).
[ -f "$ROOT/.goreleaser.enterprise.yaml" ] || { echo "release-preflight_test: SKIP (no .goreleaser.enterprise.yaml: a Community tree, no EE release path)"; exit 0; }
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
mkdir "$TMP/bin"
cat > "$TMP/bin/gh" <<'GH'
#!/usr/bin/env bash
# Count every call so a test can assert a transient failure was retried and a
# permanent one was NOT. A retry loop that spins on a 403 is as wrong as one
# that gives up on a 503.
echo x >> "$CALLS"
case "$*" in
  # #1781: is the commit on main? `compare/main...SHA` answers it.
  *compare/main...*)
    case "$SCENARIO" in
      branch-ahead) echo ahead ;;
      branch-diverged) echo diverged ;;
      on-main-behind) echo behind ;;
      no-ancestor) echo 'gh: No common ancestor between main and x. (HTTP 404)' >&2; exit 1 ;;
      odd-answer) echo null ;;
      empty-answer) : ;;
      compare-down) echo 'gh: Server Error (HTTP 503)' >&2; exit 1 ;;
      *) echo identical ;;
    esac ;;
  *actions/workflows*) [ "$SCENARIO" != no-ci ] && echo 123 || true ;;
  # P6 (#118): the run counts only when its full-run job succeeded.
  *actions/runs/*/jobs*)
    case "$SCENARIO" in
      scoped) : ;;
      full-skipped) echo skipped ;;
      full-failed) echo failure ;;
      *) echo success ;;
    esac ;;
  *releases/tags*)
    case "$SCENARIO" in
      published) echo '{"draft":false,"assets":[{"name":"checksums.txt.asc"},{"name":"checksums.txt"},{"name":"vornik-release.asc"},{"name":"a.rpm"},{"name":"a.deb"}]}' ;;
      partial) echo '{"draft":false,"assets":[]}' ;;
      forbidden) echo 'gh: Forbidden (HTTP 403)' >&2; exit 1 ;;
      ratelimited) echo 'gh: API rate limit exceeded (HTTP 403)' >&2; exit 1 ;;
      flaky)
        # Two 503s, then the honest 404 of a release that does not exist yet.
        # (Calls 1 to 3 were the comparison with main, the workflow runs and
        # the full-run jobs, so the 503s are calls 4 and 5.)
        if [ "$(wc -l < "$CALLS")" -lt 6 ]; then
          echo 'gh: Server Error (HTTP 503)' >&2; exit 1
        fi
        # Deliberately WITHOUT the parentheses, so the status parser is proven
        # tolerant of both message shapes: a parser that only matched "(HTTP
        # 404)" would read this as a network error and retry an answer.
        echo '{"message":"Not Found","status":"404"}'; echo 'HTTP 404' >&2; exit 1 ;;
      unreachable) echo 'gh: connection refused' >&2; exit 1 ;;
      always5xx) echo 'gh: Server Error (HTTP 503)' >&2; exit 1 ;;
      *) echo '{"message":"Not Found","status":"404"}'; echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
    esac ;;
  *) exit 2 ;;
esac
GH
chmod +x "$TMP/bin/gh"
# The retry backoff must not make the suite sleep for real.
printf '#!/usr/bin/env bash\nexit 0\n' > "$TMP/bin/sleep"
chmod +x "$TMP/bin/sleep"
export PATH="$TMP/bin:$PATH" GITHUB_REF=refs/tags/2026.9.3 GITHUB_REF_NAME=2026.9.3 GITHUB_REPOSITORY=EaseIT-cz/vornik GPG_PRIVATE_KEY=test RUNNER_TEMP="$TMP" GITHUB_OUTPUT="$TMP/out" SCENARIO=new CALLS="$TMP/calls"
: > "$CALLS"
bash "$ROOT/scripts/release-preflight.sh"
grep -q 'published=false' "$GITHUB_OUTPUT"
SCENARIO=published bash "$ROOT/scripts/release-preflight.sh"
grep -q 'published=true' "$GITHUB_OUTPUT"
# audit 2026-10-12 (#118): a successful run that was not full (no full-run
# job, or one skipped or failed) is not evidence for a release.
for SCENARIO in no-ci scoped full-skipped full-failed partial forbidden; do
 export SCENARIO
 if bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1; then echo "unexpected pass: $SCENARIO"; exit 1; fi
done
# #1781 (security audit #1697, 2026-12-31): a tag on a branch had a full green
# CI run and would have been signed. A release comes from main, and an answer
# that is not "on main" never counts as one. Each has a full CI run here, so
# only the comparison can refuse it.
for SCENARIO in branch-ahead branch-diverged no-ancestor odd-answer empty-answer compare-down; do
 export SCENARIO
 if out=$(bash "$ROOT/scripts/release-preflight.sh" 2>&1); then echo "unexpected pass: $SCENARIO"; exit 1; fi
 case "$SCENARIO" in compare-down|odd-answer|empty-answer) want='Cannot ask GitHub' ;; *) want='is not on main' ;; esac
 grep -q "$want" <<<"$out" || { echo "$SCENARIO: refused for another reason: $out"; exit 1; }
done
for sha in main 'main?x=' 0123abc; do
 if out=$(bash "$ROOT/scripts/release-on-main.sh" "$sha" 2>&1) || ! grep -q 'not a full commit id' <<<"$out"; then echo "accepted as a commit: $sha"; exit 1; fi
done
# main moves on after the tagged commit; that commit is still on it.
SCENARIO=on-main-behind bash "$ROOT/scripts/release-preflight.sh" >/dev/null
export SCENARIO=new
# GoReleaser v2.18.1 rejects ent-v tags as invalid semantic versions.
if GITHUB_REF_NAME=ent-v2026.9.3 bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1; then exit 1; fi
if GITHUB_REF=refs/heads/main bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1; then exit 1; fi
if GPG_PRIVATE_KEY='' bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1; then exit 1; fi

# --- transient API failures are retried, permanent ones are not -------------
#
# A 5xx is not an answer. Reading "no such release" out of one would let the
# run rebuild and re-publish over a release that already exists; failing on it
# with no retry strands the release on a hiccup. Both are regressions, so both
# directions are pinned here.

# Two 503s then a real 404: the run must recover and report an unpublished tag.
: > "$CALLS"; : > "$GITHUB_OUTPUT"
SCENARIO=flaky bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1 \
  || { echo 'transient 5xx was not retried'; exit 1; }
grep -q 'published=false' "$GITHUB_OUTPUT" || { echo 'flaky run did not reach the 404 answer'; exit 1; }
[ "$(wc -l < "$CALLS")" -ge 6 ] || { echo 'flaky run did not actually retry'; exit 1; }

# A 5xx that never clears must still fail — retrying is not the same as
# pretending the API answered.
: > "$CALLS"
if SCENARIO=always5xx bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1; then
  echo 'a permanently failing API must not be treated as an answer'; exit 1
fi
[ "$(wc -l < "$CALLS")" -ge 5 ] || { echo 'always-5xx did not exhaust its attempts'; exit 1; }

# A throttled 403 says so in its body and is retried.
: > "$CALLS"
if SCENARIO=ratelimited GH_API_ATTEMPTS=3 bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1; then
  echo 'rate-limited run should still fail once attempts are exhausted'; exit 1
fi
[ "$(wc -l < "$CALLS")" -ge 3 ] || { echo 'a rate-limit 403 must be retried'; exit 1; }

# A plain 403 is a permissions ANSWER. Spinning on it wastes the release's
# time and hides a misconfigured token behind a timeout.
: > "$CALLS"
if SCENARIO=forbidden bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1; then exit 1; fi
[ "$(wc -l < "$CALLS")" -eq 4 ] || { echo "a permanent 403 must not be retried (calls: $(wc -l < "$CALLS"))"; exit 1; }

# A connection error carries no HTTP status at all, and is transient.
: > "$CALLS"
if SCENARIO=unreachable GH_API_ATTEMPTS=3 bash "$ROOT/scripts/release-preflight.sh" >/dev/null 2>&1; then exit 1; fi
[ "$(wc -l < "$CALLS")" -ge 3 ] || { echo 'a connection error must be retried'; exit 1; }

# The agent-digests job signs too, and a dispatch starts it from any ref: it
# asks the same question before the step that gets the key. The release job
# asks it through the preflight, before any other step gets the key.
python3 - "$ROOT/.github/workflows/release.yaml" <<'PY'
import sys, yaml
jobs = yaml.safe_load(open(sys.argv[1]))["jobs"]
asks = {"goreleaser": "bash scripts/release-preflight.sh", "agent-digests": 'bash scripts/release-on-main.sh "$GITHUB_SHA"'}
signing = {n for n, j in jobs.items() if "GPG_PRIVATE_KEY" in str(j)}
if signing != set(asks):
    sys.exit(f"jobs with the signing key: {sorted(signing)}; this test knows {sorted(asks)}")
for name, command in asks.items():
    steps = jobs[name]["steps"]
    rule = [i for i, s in enumerate(steps) if s.get("run", "").strip() == command]
    # The preflight's own step has the key: it checks that there is one.
    key = [i for i, s in enumerate(steps) if "GPG_PRIVATE_KEY" in str(s.get("env", "")) and i not in rule]
    if not key or not rule or rule[0] >= key[0] or {"if", "continue-on-error"} & set(steps[rule[0]]):
        sys.exit(f"{name} gets the signing key without first asking whether its commit is on main")
PY

echo 'release preflight: PASS'
