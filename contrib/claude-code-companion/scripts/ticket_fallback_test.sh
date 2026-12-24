#!/usr/bin/env bash
# GitHub #1227 (LLD 25, Amendment 2026-12-21; found at production): with the
# key saved only in the plugin's options, Claude Code gives the slash commands
# no key. /upload and /rag-ingest then ask for a one-use call ticket and send
# the files with it on a second run; /remember and /memory-correct hand the
# call to the MCP tool of the same name. Runs each command's real block,
# substituted as Claude Code substitutes it, against a one-shot local server.
#
# Run: bash contrib/claude-code-companion/scripts/ticket_fallback_test.sh
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"; ROOT="$(cd "$HERE/.." && pwd)"
TMP="$(mktemp -d)"; trap 'rm -rf "$TMP"; [ -n "${SRV:-}" ] && kill "$SRV" 2>/dev/null' EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok   $*"; }

# One-shot server: records the Authorization header and the tool name;
# answers 200 with a delegate result, or the status in $TMP/status.
serve() {
  : > "$TMP/port"; rm -f "$TMP/auth" "$TMP/tool"
  python3 -I - "$TMP" >"$TMP/port" <<'PY' &
import http.server, json, sys, os
out = sys.argv[1]
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        open(os.path.join(out, "auth"), "w").write(self.headers.get("Authorization", ""))
        req = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        open(os.path.join(out, "tool"), "w").write(req.get("params", {}).get("name", ""))
        code = int(open(os.path.join(out, "status")).read()) if os.path.exists(os.path.join(out, "status")) else 200
        text = json.dumps({"task_id": "task_1227", "status": "QUEUED", "project": "p"})
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "result": {"content": [{"type": "text", "text": text}]}}).encode()
        self.send_response(code); self.send_header("Content-Type", "application/json"); self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def log_message(self, *a): pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
s.timeout = 15
print(s.server_address[1], flush=True)
s.handle_request()
PY
  SRV=$!
  for _ in $(seq 1 50); do [ -s "$TMP/port" ] && break; sleep 0.1; done
  PORT="$(cat "$TMP/port")"; [ -n "$PORT" ] || fail "server did not start"
}

# block <command> <arguments> <url option>: the fenced block, substituted.
block() {
  # shellcheck disable=SC2016 # the sed patterns are literal text
  awk '/^```!$/{f=1; next} f && /^```$/{exit} f' "$ROOT/commands/$1.md" \
    | sed -e "s#\\\$ARGUMENTS#$2#" -e "s#\${CLAUDE_PLUGIN_ROOT}#$ROOT#g" -e "s#\${user_config.vornik_url}#$3#g" > "$TMP/block.sh"
}
# No key, no sign-in, no vornikctl: what a key saved only in the options leaves.
run_block() { env -i HOME="$TMP" PATH="/usr/bin:/bin" TMPDIR="$TMP" "$@" bash "$TMP/block.sh" </dev/null 2>&1; }

printf 'a design note long enough to pass every floor\n' > "$TMP/doc.md"

# step <output>: the printed second command, from its first line to the
# heredoc's end, indentation removed.
step() { awk '/--ticket-stdin/{f=1} f{sub(/^ +/, ""); print} f&&/^ *VORNIK_TICKET$/{exit}' <<<"$1"; }
# kept <command>: the arguments file the command names.
kept() { python3 -c 'import shlex,sys; w=shlex.split(sys.argv[1].splitlines()[0]); print(w[w.index("--ticket-stdin")+1])' "$1"; }
# mode <file>: its permission bits, portably.
mode() { python3 -c 'import os,sys; print(oct(os.stat(sys.argv[1]).st_mode & 0o777)[2:])' "$1"; }

# --- /upload: no key -> asks for a ticket, sends nothing ---
serve
block upload "companion-doc-review \"check this\" $TMP/doc.md" "http://127.0.0.1:$PORT"
OUT="$(run_block)"
grep -q '^VORNIK_NEEDS_TICKET$' <<<"$OUT" || fail "/upload with no key did not ask for a ticket: $OUT"
grep -q '^VORNIK_UPLOAD_END$' <<<"$OUT" || fail "/upload lost its end marker"
[ ! -s "$TMP/auth" ] || fail "/upload with no key sent a request"
kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; SRV=
pass "/upload with no key asks for a ticket and sends nothing"

# The printed command, run as the model would, with the ticket on stdin; the
# URL came from the plugin option (no VORNIK_URL in the environment).
CMD="$(step "$OUT")"
[ -n "$CMD" ] || fail "no command to run with the ticket: $OUT"
grep -q '^VORNIK_TICKET$' <<<"$CMD" || fail "the ticket is not passed through a heredoc: $CMD"
KEPT="$(kept "$CMD")"
[ -f "$KEPT" ] || fail "the arguments were not kept for the ticket run"
[ "$(mode "$KEPT")" = 600 ] || fail "the kept arguments file is not 0600"
serve
CMD="${CMD//<ticket>/vo_tk_canary1227}"
CMD="$(sed -E "s#VORNIK_URL=('[^']*'|[^ ]*)#VORNIK_URL='http://127.0.0.1:$PORT'#" <<<"$CMD")"
OUT2="$(env -i HOME="$TMP" PATH="/usr/bin:/bin" TMPDIR="$TMP" bash -c "$CMD" 2>&1)"
wait "$SRV" 2>/dev/null; SRV=
[ "$(cat "$TMP/auth")" = "Bearer vo_tk_canary1227" ] || fail "the ticket run sent '$(cat "$TMP/auth" 2>/dev/null)'; output: $OUT2"
[ "$(cat "$TMP/tool")" = delegate ] || fail "the ticket run called '$(cat "$TMP/tool")'"
grep -q 'task_id: task_1227' <<<"$OUT2" || fail "the ticket run did not report the task: $OUT2"
! grep -q vo_tk_canary1227 <<<"$OUT2" || fail "the ticket run printed the ticket"
[ ! -e "$KEPT" ] || fail "the kept arguments file outlived the ticket run"
pass "the ticket run sends the ticket as the bearer, reports the task and removes the kept arguments"

# --- a refused ticket says how to get another, and still removes the file ---
serve
block upload "companion-doc-review \"check this\" $TMP/doc.md" "http://127.0.0.1:$PORT"
OUT="$(run_block)"; kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; SRV=
CMD="$(step "$OUT")"; KEPT="$(kept "$CMD")"
echo 401 > "$TMP/status"; serve
CMD="$(sed -E -e "s#VORNIK_URL=('[^']*'|[^ ]*)#VORNIK_URL='http://127.0.0.1:$PORT'#" -e "s#<ticket>#vo_tk_spent#" <<<"$CMD")"
OUT2="$(env -i HOME="$TMP" PATH="/usr/bin:/bin" TMPDIR="$TMP" bash -c "$CMD" 2>&1)"; wait "$SRV" 2>/dev/null; SRV=; rm -f "$TMP/status"
grep -q 'Call call_ticket again' <<<"$OUT2" || fail "a refused ticket did not say how to get another: $OUT2"
[ ! -e "$KEPT" ] || fail "a refused ticket run left the kept arguments"
pass "a refused ticket says to call call_ticket again"

# --- a ticket that does not allow the call: a new one will not help (#1231) ---
serve
block upload "companion-doc-review \"check this\" $TMP/doc.md" "http://127.0.0.1:$PORT"
OUT="$(run_block)"; kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; SRV=
CMD="$(step "$OUT")"
echo 403 > "$TMP/status"; serve
CMD="$(sed -E -e "s#VORNIK_URL=('[^']*'|[^ ]*)#VORNIK_URL='http://127.0.0.1:$PORT'#" -e "s#<ticket>#vo_tk_forbidden#" <<<"$CMD")"
OUT2="$(env -i HOME="$TMP" PATH="/usr/bin:/bin" TMPDIR="$TMP" bash -c "$CMD" 2>&1)"; wait "$SRV" 2>/dev/null; SRV=; rm -f "$TMP/status"
grep -q 'A new ticket will not help' <<<"$OUT2" || fail "a 403 on a ticket gave no reason: $OUT2"
pass "a ticket that does not allow the call says a new one will not help"

# --- a quote in TMPDIR cannot break out of the printed command (review) ---
QT="$TMP/it's here"; mkdir -p "$QT"
serve
block upload "companion-doc-review \"check this\" $TMP/doc.md" "http://127.0.0.1:$PORT"
OUT="$(env -i HOME="$TMP" PATH="/usr/bin:/bin" TMPDIR="$QT" bash "$TMP/block.sh" </dev/null 2>&1)"; kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; SRV=
CMD="$(step "$OUT")"
[ -n "$CMD" ] || fail "no command printed with a quote in TMPDIR: $OUT"
serve
CMD="$(sed -E -e "s#VORNIK_URL=('[^']*'|[^ ]*)#VORNIK_URL='http://127.0.0.1:$PORT'#" -e "s#<ticket>#vo_tk_quoted#" <<<"$CMD")"
OUT2="$(env -i HOME="$TMP" PATH="/usr/bin:/bin" bash -c "$CMD" 2>&1)"; wait "$SRV" 2>/dev/null; SRV=
[ "$(cat "$TMP/auth")" = "Bearer vo_tk_quoted" ] || fail "a quote in TMPDIR broke the printed command: $OUT2"
[ -z "$(ls -A "$QT")" ] || fail "the kept arguments were left in a quoted TMPDIR"
pass "a quote in TMPDIR is shell-quoted in the printed command"

# --- an abandoned kept file is swept by the next run (review b49c) ---
old="$TMP/vornik-ticket-args-abandoned"; : > "$old"; touch -d '20 minutes ago' "$old"
young="$TMP/vornik-ticket-args-young"; : > "$young"
serve
block upload "companion-doc-review \"check this\" $TMP/doc.md" "http://127.0.0.1:$PORT"
run_block >/dev/null; kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; SRV=
[ ! -e "$old" ] || fail "an abandoned kept file was not swept"
[ -e "$young" ] || fail "a kept file still in use was swept"
pass "an abandoned kept file is swept; one in use is kept"

# --- and by a run that has a key (#1231) ---
: > "$old"; touch -d '20 minutes ago' "$old"
serve
block upload "companion-doc-review \"check this\" $TMP/doc.md" "http://127.0.0.1:$PORT"
run_block VORNIK_COMPANION_TOKEN=sk-vornik-sweep >/dev/null; wait "$SRV" 2>/dev/null; SRV=
[ ! -e "$old" ] || fail "a run with a key left an abandoned kept file"
pass "a run with a key sweeps an abandoned kept file"

# --- a key in the environment still wins: no ticket step ---
serve
block upload "companion-doc-review \"check this\" $TMP/doc.md" "http://127.0.0.1:$PORT"
OUT="$(run_block VORNIK_COMPANION_TOKEN=sk-vornik-env)"; wait "$SRV" 2>/dev/null; SRV=
[ "$(cat "$TMP/auth")" = "Bearer sk-vornik-env" ] || fail "a key in the environment was not used: $OUT"
pass "a key in the environment is used as before"

# --- /rag-ingest: the same ticket step ---
serve
block rag-ingest "$TMP/doc.md" "http://127.0.0.1:$PORT"
OUT="$(run_block)"; kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; SRV=
grep -q '^VORNIK_NEEDS_TICKET$' <<<"$OUT" || fail "/rag-ingest with no key did not ask for a ticket: $OUT"
grep -q 'rag_ingest_cmd.py' <<<"$OUT" || fail "/rag-ingest named the wrong script: $OUT"
pass "/rag-ingest with no key asks for a ticket"

# --- /remember and /memory-correct hand the call to the MCP tool ---
for c in remember:remember memory-correct:memory_correct; do
  cmd="${c%%:*}"; tool="${c##*:}"
  serve
  block "$cmd" "a note long enough to keep" "http://127.0.0.1:$PORT"
  OUT="$(run_block)"; kill "$SRV" 2>/dev/null; wait "$SRV" 2>/dev/null; SRV=
  grep -q '^VORNIK_USE_MCP_TOOL$' <<<"$OUT" || fail "/$cmd with no key did not hand over to the MCP tool: $OUT"
  grep -q "MCP tool $tool now" <<<"$OUT" || fail "/$cmd named the wrong tool: $OUT"
  [ ! -s "$TMP/auth" ] || fail "/$cmd with no key sent a request"
  pass "/$cmd with no key hands the call to the $tool MCP tool"
done
echo "PASS: ticket_fallback_test"
