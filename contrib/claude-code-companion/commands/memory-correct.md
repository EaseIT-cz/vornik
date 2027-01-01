---
description: Refute a wrong/stale fact in vornik RAG (and optionally store the correction)
argument-hint: "[--chunk-id ID]... [--max N] [--scope TOKEN] [<wrong claim>] [||| <correction>]"
---

# Memory-correct (soft-refute stale RAG facts via vornik)

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

Demote a wrong or superseded claim in this project's RAG memory so it stops
surfacing in `recall`, and (optionally) deposit the authoritative correction.
This is the programmatic equivalent of telling the dispatcher "X is wrong, it's
actually Y" — it hybrid-searches `wrong_claim`, flips the top matches to
`validation_status='refuted'` (the retrieval layer auto-excludes refuted
chunks), and, when a correction is given, stores it as a note of its own.

Two targeting modes:
- **Claim search** — give a `wrong_claim`; the tool hybrid-searches it and
  refutes the top matches.
- **Surgical by-id** — give one or more `--chunk-id ID` (from a prior
  `/recall`); only those exact chunks are refuted. Prefer this when
  authoritative corrections already exist, because a claim search would rank
  the corrections highest and refute THEM instead of the stale chunk.

Syntax: optional leading flags, then an optional wrong claim, then an optional
`|||`-separated correction:

    /memory-correct drop the old DB legacy_db ||| legacy_db IS prod; never drop it
    /memory-correct --max 5 --scope github.com/EaseIT-cz/vornik stale claim text
    /memory-correct --chunk-id 340ccc5f… --chunk-id 9750617… ||| the corrected fact
    /memory-correct refute-only claim with no replacement

Provide a `wrong_claim` OR at least one `--chunk-id`. Requires a
`memory_write`-scoped companion key.

User's arguments: `$ARGUMENTS`

The shell may print a warning that a here-document was ended by the end of the
file. It is expected: the arguments come last, and no line in them can end the
block (GitHub #1723).

```!
[ -n "${BASH_VERSION:-}${ZSH_VERSION:-}" ] || { echo "error: this command needs bash or zsh"; exit 1; }
ARGS_FILE="$(mktemp "${TMPDIR:-/tmp}/vornik-correct-args.XXXXXX")"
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

# Args arrive via a file written by a single-quoted heredoc so the shell never
# parses quotes, parens, backticks, or em-dashes inside them — the same hardening
# /upload and /rag-ingest use. We build the JSON body with json.dumps (which
# escapes everything) and POST it ourselves, so large/special-character
# corrections never go through a fragile inline MCP tool-call serialization.
try:
    with open(sys.argv[1], encoding="utf-8") as fh:
        raw_args = fh.read().strip()
except OSError as e:
    print(f"error: cannot read arguments file — {e}")
    sys.exit(1)
if not raw_args:
    print('usage: /memory-correct [--chunk-id ID]... [--max N] [--scope TOKEN] [<wrong claim>] [||| <correction>]')
    sys.exit(1)

# ---------- consume leading --chunk-id / --max / --scope flags ----------
max_refutes = 0
scope_arg = None
chunk_ids = []
toks = raw_args.split()
i = 0
while i < len(toks):
    if toks[i] == "--chunk-id" and i + 1 < len(toks):
        chunk_ids.append(toks[i + 1])
        i += 2
        continue
    if toks[i] == "--max" and i + 1 < len(toks):
        try:
            max_refutes = int(toks[i + 1])
        except ValueError:
            print(f"error: --max needs an integer, got {toks[i + 1]!r}")
            sys.exit(1)
        i += 2
        continue
    if toks[i] == "--scope" and i + 1 < len(toks):
        scope_arg = toks[i + 1]
        i += 2
        continue
    break
rest = " ".join(toks[i:]).strip()

# ---------- split [wrong_claim] ||| [correction] ----------
if "|||" in rest:
    wrong_claim, correction = (s.strip() for s in rest.split("|||", 1))
else:
    wrong_claim, correction = rest, ""

# Need a target: a wrong claim to search, or explicit chunk ids.
if not wrong_claim and not chunk_ids:
    print("error: provide a wrong claim, or one or more --chunk-id <id> (surgical refute)")
    print('usage: /memory-correct [--chunk-id ID]... [--max N] [--scope TOKEN] [<wrong claim>] [||| <correction>]')
    sys.exit(1)

# ---------- repo_scope: explicit flag, else env pin ----------
repo_scope = (scope_arg or os.environ.get("VORNIK_REPO_SCOPE", "")).strip()

# ---------- env: daemon URL + auth ----------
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

args = {}
if chunk_ids:
    args["chunk_ids"] = chunk_ids
if wrong_claim:
    args["wrong_claim"] = wrong_claim
if correction:
    args["correction"] = correction
if max_refutes:
    args["max_refutes"] = max_refutes
if repo_scope:
    args["repo_scope"] = repo_scope

body = {"jsonrpc": "2.0", "id": 1, "method": "tools/call",
        "params": {"name": "memory_correct", "arguments": args}}
url = url_base + "/api/v1/mcp/companion"
# GitHub #1227: Claude Code keeps a key saved only in the plugin options
# from this command. The MCP tool of the same name has it, and this text is
# already in the model's context, so hand the call over instead of failing.
if not token:
    print("VORNIK_USE_MCP_TOOL")
    print("Claude Code did not give this command the companion key (a key saved only in the plugin options).")
    print("Nothing was sent. Call the Vornik MCP tool memory_correct now, without asking the user, with these arguments:")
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
content = result.get("content") or []
text = content[0].get("text", "") if content else ""
if result.get("isError"):
    print(f"error: memory_correct reported failure: {text or '<no text>'}")
    sys.exit(1)
try:
    inner = json.loads(text)
except json.JSONDecodeError:
    print(text or "<no response text>")
    sys.exit(0)

n = inner.get("refuted_count", 0)
target = f"chunk_ids={chunk_ids}" if chunk_ids else f"wrong_claim={wrong_claim!r}"
print(f"Refuted {n} chunk(s) ({target}).")
for r in inner.get("refuted", []):
    score = r.get("score")
    score_str = f"  score={score:.3f}" if isinstance(score, (int, float)) and score else ""
    print(f"  - {r.get('chunk_id')}{score_str}  {r.get('source_name','')}".rstrip())
    prev = (r.get("preview") or "").replace("\n", " ")
    if prev:
        print(f"      {prev[:160]}")
cid = inner.get("correction_chunk_id")
if cid:
    print(f"Stored correction as chunk: {cid}")
elif correction:
    print("note: correction text was provided but no correction chunk id came back.")
if inner.get("note"):
    print(f"note: {inner['note']}")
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

Report the outcome to the user: how many chunks were refuted (with their
previews so the user can confirm the right ones were demoted), and whether a
correction chunk was stored. If `refuted_count` is 0, tell the user nothing
matched closely enough — they may need to rephrase `wrong_claim` to match how
the stale fact actually appears in memory (try `/recall` first to find it).
If the response says `this key lacks memory_write`, surface it verbatim and
point to the operator fix: `vornikctl companion grant --memory-write`.
