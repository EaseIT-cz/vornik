#!/usr/bin/env bash
# vornik-auth.sh — the plugin's one credential resolver (LLD 25 F4.1 A, the
# Claude Code plugin half; GitHub #1024).
#
# Usage: vornik-auth.sh <mode> [--header-json]
#
#   mode   "key", "signin", or absent. The hooks and commands pass the
#          plugin option companion_auth; the MCP entry's helper passes none
#          (GitHub #1117). Absent or empty: CLAUDE_PLUGIN_OPTION_COMPANION_AUTH,
#          then VORNIK_COMPANION_AUTH, then "key". A set mode is never overridden, so a key user is never
#          switched to a sign-in.
#   key    prints the companion key: VORNIK_COMPANION_TOKEN, else the plugin
#          option CLAUDE_PLUGIN_OPTION_COMPANION_TOKEN. No key: nothing, exit 1.
#          Nothing new runs in this mode.
#   signin prints the token of the machine's `vornikctl companion login`
#          (`vornikctl companion token`, refreshed under the key file's lock).
#          No vornikctl, not signed in, or a refused refresh: nothing, exit 1.
#
#   --header-json  the form Claude Code's headersHelper reads. In key mode it
#          prints {} (the MCP entry's static header carries the key); in
#          signin mode the Authorization header, or {} when the sign-in
#          cannot be used (the request then carries no credential and Vornik
#          answers 401 with its sign-in challenge).
#
# It takes no credential as an argument (process arguments are readable by
# other users) and writes none to stderr.
set -u

# Arguments in any order: --header-json is the flag wherever it appears, and
# anything else is the mode. With the option empty, Claude Code may pass
# "--header-json" alone (an empty substitution leaves no argument), so it must
# never be read as the mode (review 234f F2).
mode=""
header=0
for a in "$@"; do
  case "$a" in
    --header-json) header=1 ;;
    *) mode="$a" ;;
  esac
done
# No mode argument (the MCP entry's helper, since Claude Code refuses
# ${user_config.*} in a headersHelper: GitHub #1117): the option's variable,
# when Claude Code passes it, then VORNIK_COMPANION_AUTH. Claude Code 2.1.346
# passes neither options nor a server's env block to the helper, only its own
# process environment (measured 2026-12-14).
[ -n "$mode" ] || mode="${CLAUDE_PLUGIN_OPTION_COMPANION_AUTH:-}"
[ -n "$mode" ] || mode="${VORNIK_COMPANION_AUTH:-}"
[ -n "$mode" ] || mode=key

case "$mode" in
  key)
    if [ "$header" = 1 ]; then echo '{}'; exit 0; fi
    tok="${VORNIK_COMPANION_TOKEN:-${CLAUDE_PLUGIN_OPTION_COMPANION_TOKEN:-}}"
    [ -n "$tok" ] || exit 1
    printf '%s\n' "$tok"
    ;;
  signin)
    if ! command -v vornikctl >/dev/null 2>&1; then
      [ "$header" = 1 ] && echo '{}'
      echo "vornik-auth: signin mode needs vornikctl on the PATH (run vornikctl companion login)" >&2
      exit 1
    fi
    if [ "$header" = 1 ]; then
      if out=$(vornikctl companion token --header-json 2>/dev/null) && [ -n "$out" ]; then
        printf '%s\n' "$out"
      else
        echo '{}'
        echo "vornik-auth: the vornikctl sign-in is not usable (run vornikctl companion login)" >&2
        exit 1
      fi
    else
      if out=$(vornikctl companion token 2>/dev/null) && [ -n "$out" ]; then
        printf '%s\n' "$out"
      else
        echo "vornik-auth: the vornikctl sign-in is not usable (run vornikctl companion login)" >&2
        exit 1
      fi
    fi
    ;;
  *)
    echo "vornik-auth: unknown mode '$mode' (want key or signin)" >&2
    exit 2
    ;;
esac
