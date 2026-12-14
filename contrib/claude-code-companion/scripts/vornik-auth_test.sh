#!/usr/bin/env bash
# Tests for vornik-auth.sh, the plugin's one credential resolver (LLD 25
# F4.1 A, the Claude Code plugin half; GitHub #1024).
#
# What it must keep: a key user is never switched to a sign-in (mode key runs
# nothing new), the precedence (a set option, then VORNIK_COMPANION_AUTH, then
# key), the headersHelper form ({} when the static header carries the key),
# and no credential on stderr or in its own arguments.
#
# Run: bash contrib/claude-code-companion/scripts/vornik-auth_test.sh
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
SH="$HERE/vornik-auth.sh"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"' EXIT
pass=0; fail=0
ok()  { pass=$((pass+1)); echo "  ok: $*"; }
bad() { fail=$((fail+1)); echo "  FAIL: $*"; }

# A stub vornikctl: `companion token [--header-json]` prints the stub token
# (or fails when STUB_FAIL is set) and records that it ran.
mkdir -p "$TMP/bin"
cat > "$TMP/bin/vornikctl" <<'STUB'
#!/usr/bin/env bash
echo ran >> "$STUB_LOG"
[ -n "${STUB_FAIL:-}" ] && { echo "error: not signed in" >&2; exit 1; }
[ "$1 $2" = "companion token" ] || exit 2
if [ "${3:-}" = "--header-json" ]; then echo '{"Authorization":"Bearer vo_at_stub"}'; else echo vo_at_stub; fi
STUB
chmod +x "$TMP/bin/vornikctl"
export STUB_LOG="$TMP/stub.log"

run() {  # env... -- args...: stdout to $TMP/out, stderr to $TMP/err, rc echoed
  local envs=() ; while [ "$1" != "--" ]; do envs+=("$1"); shift; done; shift
  : > "$STUB_LOG"
  env -i HOME="$TMP" PATH="$TMP/bin:/usr/bin:/bin" "${envs[@]}" bash "$SH" "$@" >"$TMP/out" 2>"$TMP/err"; echo $?
}
out() { cat "$TMP/out"; }
stubran() { [ -s "$STUB_LOG" ]; }

# mode key: the environment key, then the plugin option; vornikctl never runs
rc=$(run VORNIK_COMPANION_TOKEN=sk-vornik-env -- key)
if [ "$rc" = 0 ] && [ "$(out)" = sk-vornik-env ] && ! stubran; then ok "key: the environment variable"; else bad "key env: rc=$rc out=$(out)"; fi
rc=$(run CLAUDE_PLUGIN_OPTION_COMPANION_TOKEN=sk-vornik-opt -- key)
if [ "$rc" = 0 ] && [ "$(out)" = sk-vornik-opt ] && ! stubran; then ok "key: the plugin option"; else bad "key option: rc=$rc out=$(out)"; fi
rc=$(run VORNIK_COMPANION_TOKEN=sk-vornik-env -- key --header-json)
if [ "$rc" = 0 ] && [ "$(out)" = '{}' ] && ! stubran; then ok "key --header-json: {} (the static header carries the key)"; else bad "key header: rc=$rc out=$(out)"; fi
rc=$(run -- key)
if [ "$rc" = 1 ] && [ -z "$(out)" ] && ! stubran; then ok "key with no key: nothing, exit 1, no vornikctl"; else bad "key none: rc=$rc out=$(out)"; fi

# mode signin: vornikctl's token; {} and exit 1 when it is missing or fails
rc=$(run -- signin)
if [ "$rc" = 0 ] && [ "$(out)" = vo_at_stub ]; then ok "signin: vornikctl's token"; else bad "signin: rc=$rc out=$(out)"; fi
rc=$(run -- signin --header-json)
if [ "$rc" = 0 ] && [ "$(out)" = '{"Authorization":"Bearer vo_at_stub"}' ]; then ok "signin --header-json: the header"; else bad "signin header: rc=$rc out=$(out)"; fi
rc=$(run STUB_FAIL=1 -- signin --header-json)
if [ "$rc" = 1 ] && [ "$(out)" = '{}' ]; then ok "signin, vornikctl failing: {} exit 1"; else bad "signin fail: rc=$rc out=$(out)"; fi
rc=$(env -i HOME="$TMP" PATH="/usr/bin:/bin" bash "$SH" signin --header-json >"$TMP/out" 2>"$TMP/err"; echo $?)
if [ "$rc" = 1 ] && [ "$(out)" = '{}' ]; then ok "signin, no vornikctl on PATH: {} exit 1"; else bad "signin missing: rc=$rc out=$(out)"; fi

# precedence: a set option wins; VORNIK_COMPANION_AUTH only when it is empty
rc=$(run VORNIK_COMPANION_AUTH=signin VORNIK_COMPANION_TOKEN=sk-vornik-env -- key --header-json)
if [ "$(out)" = '{}' ] && ! stubran; then ok "an explicit key is not overridden by VORNIK_COMPANION_AUTH"; else bad "override: out=$(out)"; fi
rc=$(run VORNIK_COMPANION_AUTH=signin -- "" --header-json)
if [ "$(out)" = '{"Authorization":"Bearer vo_at_stub"}' ]; then ok "empty option: VORNIK_COMPANION_AUTH decides"; else bad "env mode: out=$(out)"; fi
rc=$(run VORNIK_COMPANION_TOKEN=sk-vornik-env -- "" --header-json)
if [ "$(out)" = '{}' ] && ! stubran; then ok "empty option, no env mode: key"; else bad "default: out=$(out)"; fi

# an empty option leaves only the flag (no empty argument): never the mode
rc=$(run VORNIK_COMPANION_AUTH=signin -- --header-json)
if [ "$rc" = 0 ] && [ "$(out)" = '{"Authorization":"Bearer vo_at_stub"}' ]; then ok "the flag alone: VORNIK_COMPANION_AUTH decides"; else bad "flag alone: rc=$rc out=$(out)"; fi
rc=$(run VORNIK_COMPANION_TOKEN=sk-vornik-env -- --header-json)
if [ "$rc" = 0 ] && [ "$(out)" = '{}' ] && ! stubran; then ok "the flag alone, no env mode: key"; else bad "flag alone key: rc=$rc out=$(out)"; fi
# GitHub #1117: Claude Code refuses ${user_config.*} in a headersHelper, so the
# helper is called with the flag alone and finds the mode in its environment:
# the option's variable when Claude Code passes it, else VORNIK_COMPANION_AUTH.
rc=$(run CLAUDE_PLUGIN_OPTION_COMPANION_AUTH=signin -- --header-json)
if [ "$rc" = 0 ] && [ "$(out)" = '{"Authorization":"Bearer vo_at_stub"}' ]; then ok "#1117: the flag alone takes signin from the option's variable"; else bad "#1117 option var: rc=$rc out=$(out)"; fi
rc=$(run CLAUDE_PLUGIN_OPTION_COMPANION_AUTH=key VORNIK_COMPANION_AUTH=signin VORNIK_COMPANION_TOKEN=sk-vornik-env -- --header-json)
if [ "$(out)" = '{}' ] && ! stubran; then ok "#1117: the option's key is not overridden by VORNIK_COMPANION_AUTH"; else bad "#1117 option key: out=$(out)"; fi
rc=$(run CLAUDE_PLUGIN_OPTION_COMPANION_AUTH=signin VORNIK_COMPANION_TOKEN=sk-vornik-env -- key --header-json)
if [ "$(out)" = '{}' ] && ! stubran; then ok "#1117: an explicit mode argument still wins"; else bad "#1117 arg wins: out=$(out)"; fi
# The regression itself: the MCP entry's helper carries no option.
# shellcheck disable=SC2016 # the patterns match the file's literal ${...}
{
if ! grep -q 'headersHelper.*\${user_config' "$HERE/../.mcp.json"; then ok "#1117: .mcp.json's headersHelper holds no \${user_config}"; else bad "#1117: .mcp.json's headersHelper substitutes an option: $(grep headersHelper "$HERE/../.mcp.json")"; fi
if grep -q '"headersHelper": "\${CLAUDE_PLUGIN_ROOT}/scripts/vornik-auth.sh --header-json"' "$HERE/../.mcp.json" ; then ok "#1117: the helper is the resolver with the flag alone"; else bad "#1117 helper line: $(grep headersHelper "$HERE/../.mcp.json")"; fi
}

# signin failing without --header-json prints nothing (no empty token)
rc=$(run STUB_FAIL=1 -- signin)
if [ "$rc" = 1 ] && [ -z "$(out)" ]; then ok "signin failing, plain: nothing, exit 1"; else bad "signin fail plain: rc=$rc out=$(out)"; fi

# an unknown mode is refused; no credential ever reaches stderr
rc=$(run -- sideways)
if [ "$rc" = 2 ] && grep -q "mode" "$TMP/err"; then ok "an unknown mode is refused"; else bad "unknown: rc=$rc err=$(cat "$TMP/err")"; fi
run VORNIK_COMPANION_TOKEN=sk-vornik-secret -- key >/dev/null; run STUB_FAIL=1 -- signin >/dev/null
if ! grep -rq "sk-vornik-secret\|vo_at_stub" "$TMP/err"; then ok "no credential on stderr"; else bad "stderr leaked a credential"; fi

echo "vornik-auth: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
