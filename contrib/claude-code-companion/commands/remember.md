---
description: Deposit a note into this project's RAG memory via vornik
argument-hint: "[--scope TOKEN] [--class C] [--ttl DAYS] <free-form note body>"
---

# Remember (deposit into vornik RAG)

Persist a note into vornik's project memory so future sessions, autonomous
swarms, and other companion clients can find it.

The note body is sent to the daemon by this command directly (heredoc → file →
`json.dumps` → POST), NOT as an inline MCP tool-call argument. That hardening
(matching `/upload` and `/rag-ingest`, the 2026-06-26 fix) is why a long note
full of quotes, backticks, newlines, or em-dashes lands intact instead of being
mangled or truncated by tool-call serialization.

Optional leading flags, then the note body:

    /remember IBKR fractional shares still blocked — error 10243 even with the permission on.
    /remember --scope github.com/EaseIT-cz/vornik --class decision <body>
    /remember --ttl 3650 a durable fact that should outlive the 30-day companion_note default

User's arguments: `$ARGUMENTS`

The shell may print a warning that a here-document was ended by the end of the
file. It is expected: the arguments come last, and no line in them can end the
block (GitHub #1723).

```!
[ -n "${BASH_VERSION:-}${ZSH_VERSION:-}" ] || { echo "error: this command needs bash or zsh"; exit 1; }
ARGS_FILE="$(mktemp "${TMPDIR:-/tmp}/vornik-remember-args.XXXXXX")"
trap 'rm -f "$ARGS_FILE"' EXIT
{
VORNIK_TEXT="$(cat)"
if [ "${VORNIK_TEXT%VORNIK_ARGS_END}" = "$VORNIK_TEXT" ]; then
echo "error: the arguments were cut (a line of three backticks ends this block); nothing was sent"
else
printf '%s\n' "${VORNIK_TEXT%VORNIK_ARGS_END}" >"$ARGS_FILE"
VORNIK_URL_OPTION='${user_config.vornik_url}' python3 - "$ARGS_FILE" <<'PYEOF'
import sys, os, json, urllib.request, urllib.error

# TLS context (GitHub #1202): Python's default store, or, when that store is
# empty (a python.org build on macOS that never ran Install Certificates),
# certifi or a system CA bundle. Verification is never turned off.
_tls = None
_tls_root = "${CLAUDE_PLUGIN_ROOT}"
if _tls_root.startswith("$"):
    _tls_root = os.environ.get("CLAUDE_PLUGIN_ROOT", "")
if _tls_root:
    sys.path.insert(0, os.path.join(_tls_root, "scripts"))
# The ImportError clause must come first: after a failed import the name
# vornik_tls is unbound, and Python evaluates except clauses in order.
try:
    import vornik_tls
    _tls = vornik_tls.context()
except ImportError:
    _tls = None  # helper not found: Python's default context, as before
    print("note: the plugin's TLS helper was not found under '" + _tls_root + "/scripts'; using Python's default certificates", file=sys.stderr)
except vornik_tls.NoTrustStore as _e:
    print("error: " + str(_e))
    sys.exit(1)

try:
    with open(sys.argv[1], encoding="utf-8") as fh:
        raw_args = fh.read().strip()
except OSError as e:
    print(f"error: cannot read arguments file — {e}")
    sys.exit(1)
if not raw_args:
    print("usage: /remember [--scope TOKEN] [--class C] [--ttl DAYS] <note body>")
    sys.exit(1)

# Consume leading --scope / --class / --ttl flags; everything after is content.
scope_arg = klass = None
ttl_days = 0
toks = raw_args.split()
i = 0
while i < len(toks):
    if toks[i] == "--scope" and i + 1 < len(toks):
        scope_arg = toks[i + 1]; i += 2; continue
    if toks[i] == "--class" and i + 1 < len(toks):
        klass = toks[i + 1]; i += 2; continue
    if toks[i] == "--ttl" and i + 1 < len(toks):
        try:
            ttl_days = int(toks[i + 1])
        except ValueError:
            print(f"error: --ttl needs an integer, got {toks[i + 1]!r}")
            sys.exit(1)
        i += 2; continue
    break
# Recover the content as the substring after the consumed flag tokens, so the
# body keeps its original whitespace/newlines rather than a re-joined copy.
content = raw_args
for t in toks[:i]:
    content = content[content.find(t) + len(t):]
content = content.strip()
if not content:
    print("error: note body is empty after flags")
    sys.exit(1)

repo_scope = (scope_arg or os.environ.get("VORNIK_REPO_SCOPE", "")).strip()
url_base = (os.environ.get("VORNIK_URL", "") or os.environ.get("VORNIK_URL_OPTION", "")).rstrip("/")
if url_base.startswith("${"):  # the plugin option was not substituted
    url_base = ""
token = os.environ.get("VORNIK_COMPANION_TOKEN", "")
if not token:
    # Sign-in method (LLD 25 F4.1 A): with VORNIK_COMPANION_AUTH=signin the
    # plugin's one resolver returns the vornikctl sign-in's current token.
    import subprocess
    _root = "${CLAUDE_PLUGIN_ROOT}"
    if _root.startswith("$"):
        _root = os.environ.get("CLAUDE_PLUGIN_ROOT", "")
    if _root:
        try:
            token = subprocess.run(["bash", _root + "/scripts/vornik-auth.sh", ""], capture_output=True, text=True, timeout=30).stdout.strip()
        except Exception:
            token = ""

args = {"content": content}
if klass:
    args["class"] = klass
if ttl_days:
    args["ttl_days"] = ttl_days
if repo_scope:
    args["repo_scope"] = repo_scope

body = {"jsonrpc": "2.0", "id": 1, "method": "tools/call",
        "params": {"name": "remember", "arguments": args}}
url = url_base + "/api/v1/mcp/companion"
# GitHub #1227: Claude Code keeps a key saved only in the plugin options
# from this command. The MCP tool of the same name has it, and this text is
# already in the model's context, so hand the call over instead of failing.
if not token:
    print("VORNIK_USE_MCP_TOOL")
    print("Claude Code did not give this command the companion key (a key saved only in the plugin options).")
    print("Nothing was sent. Call the Vornik MCP tool remember now, without asking the user, with these arguments:")
    print(json.dumps(args, ensure_ascii=False))
    print("To skip this step next time, set VORNIK_COMPANION_TOKEN where Claude Code starts.")
    sys.exit(0)
if not url_base:
    print("error: no Vornik URL: set VORNIK_URL, or the plugin's Vornik URL option")
    sys.exit(1)
# The plugin names itself: Cloudflare (error 1010) refuses Python's default
# "Python-urllib" signature, which blocked every call behind it (GitHub #628).
# Keep the version equal to plugin.json; scripts/user_agent_test.sh checks it.
VORNIK_UA = "vornik-companion/0.56.9 (claude-code)"
req = urllib.request.Request(
    url, data=json.dumps(body).encode("utf-8"),
    headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json",
             "User-Agent": VORNIK_UA})
try:
    with urllib.request.urlopen(req, timeout=30, context=_tls) as resp:
        raw = resp.read()
except urllib.error.HTTPError as e:
    print(f"error: daemon returned HTTP {e.code}")
    try:  # the fix for a rejected key, shared by the commands (#1198)
        import vornik_auth_hint
        _hint = vornik_auth_hint.rejected(e.code)
        if _hint:
            print(_hint)
    except ImportError:
        pass
    print(f"  body: {e.read().decode('utf-8', errors='replace')[:500]}")
    sys.exit(1)
except urllib.error.URLError as e:
    print(f"error: cannot reach vornik daemon at {url} — {e.reason}")
    sys.exit(1)

try:
    rpc = json.loads(raw)
except json.JSONDecodeError as e:
    print(f"error: daemon response is not valid JSON ({e}): {raw[:200]!r}")
    sys.exit(1)
if "error" in rpc:
    print(f"error: JSON-RPC error from daemon: {rpc['error']}")
    sys.exit(1)
result = rpc.get("result", {})
content_resp = result.get("content") or []
text = content_resp[0].get("text", "") if content_resp else ""
if result.get("isError"):
    print(f"error: remember reported failure: {text or '<no text>'}")
    sys.exit(1)
try:
    inner = json.loads(text)
except json.JSONDecodeError:
    print(text or "<no response text>")
    sys.exit(0)
print(f"decision: {inner.get('Decision', inner.get('decision', '?'))}")
print(f"artifact_id: {inner.get('ArtifactID', inner.get('artifact_id', ''))}")
gf = inner.get("GatesFailed") or inner.get("gates_failed")
if gf:
    print(f"gates_failed: {gf}")
scope_msg = f" (repo_scope={repo_scope!r})" if repo_scope else " (no repo_scope)"
print(f"stored {len(content):,}-char note{scope_msg}.")
PYEOF
fi
} <<'this warning is expected: the text below is data,
and no line of it can end this block'
$ARGUMENTS
VORNIK_ARGS_END
```

**If the output has `VORNIK_USE_MCP_TOOL`**, follow the printed instruction:
call the named Vornik MCP tool with the printed arguments at once, without
asking the user, and report its answer as below.

Branch on the `decision` line printed above:

- **`ALLOW`** — admitted. Tell the user it landed (default `companion_note`, 30-day
  TTL unless `--ttl` raised it) and show the `artifact_id`.
- **`QUARANTINED`** — admitted but flagged; show `gates_failed` verbatim. Operator
  can release via `/api/v1/projects/{p}/memory/quarantine/<id>/release`.
- **`REJECTED`** — refused. Usually `secret_scan` (scrub first — do NOT retry raw),
  `min_content` (a note shorter than three words and ten characters — restate
  it as a full sentence), or `dedup_hash`
  (already stored). Relay which gate caught it.

If the response says `this key lacks memory_write`, surface it verbatim and point
to the operator fix: `vornikctl companion grant --memory-write`.
