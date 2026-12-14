#!/usr/bin/env bash
# A slash command reaches Vornik with the vornikctl sign-in's token when no
# companion key is set (LLD 25 F4.1 A, the Claude Code plugin half; GitHub
# #1024). Runs /remember's real block, substituted as Claude Code substitutes
# it, against a one-shot local server that records the Authorization header.
#
# Run: bash contrib/claude-code-companion/scripts/command_signin_test.sh
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"; ROOT="$(cd "$HERE/.." && pwd)"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"; [ -n "${SRV:-}" ] && kill "$SRV" 2>/dev/null' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

mkdir -p "$TMP/bin"
cat > "$TMP/bin/vornikctl" <<'STUB'
#!/usr/bin/env bash
[ "$1 $2" = "companion token" ] && { echo vo_at_stub_cmd; exit 0; }
exit 2
STUB
chmod +x "$TMP/bin/vornikctl"

# One-shot server: records the Authorization header, answers remember's shape.
serve() {  # starts the server in the background; sets SRV and PORT
  : > "$TMP/port"; rm -f "$TMP/auth"
  python3 -I - "$TMP" >"$TMP/port" <<'PY' &
import http.server, json, sys, os
out = sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        open(os.path.join(out, "auth"), "w").write(self.headers.get("Authorization", ""))
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "result": {"content": [{"type": "text", "text": json.dumps({"decision": "ALLOW", "admitted": 1})}]}}).encode()
        self.send_response(200); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def log_message(self, *a): pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
s.timeout = 15  # a command that never calls returns here instead of hanging the suite
print(s.server_address[1], flush=True)
s.handle_request()
PY
  SRV=$!
  for _ in $(seq 1 50); do [ -s "$TMP/port" ] && break; sleep 0.1; done
  PORT="$(cat "$TMP/port")"; [ -n "$PORT" ] || fail "server did not start"
}

# The command's fenced block, with $ARGUMENTS and ${CLAUDE_PLUGIN_ROOT}
# substituted as Claude Code does.
# shellcheck disable=SC2016 # the sed patterns are literal text, not expansions
awk '/^```!$/{f=1; next} f && /^```$/{exit} f' "$ROOT/commands/remember.md" \
  | sed -e 's#\$ARGUMENTS#signin canary note#' -e "s#\${CLAUDE_PLUGIN_ROOT}#$ROOT#g" > "$TMP/block.sh"

case_run() {  # want env... : runs the block with env, checks the header sent
  local want="$1"; shift
  serve
  OUT="$(env -i HOME="$TMP" PATH="$TMP/bin:/usr/bin:/bin" VORNIK_URL="http://127.0.0.1:$PORT" "$@" bash "$TMP/block.sh" </dev/null 2>&1)"
  wait "$SRV" 2>/dev/null; SRV=
  [ "$(cat "$TMP/auth" 2>/dev/null)" = "$want" ] || fail "with $*: the command sent '$(cat "$TMP/auth" 2>/dev/null)', want '$want'; output: $OUT"
}
# signin, no key: the sign-in's token
case_run "Bearer vo_at_stub_cmd" VORNIK_COMPANION_AUTH=signin
# key mode (the default), a key exported: that key, exactly as before
case_run "Bearer sk-vornik-exported" VORNIK_COMPANION_TOKEN=sk-vornik-exported
echo "PASS: /remember reaches Vornik with the sign-in's token in signin mode and with the exported key in key mode"
