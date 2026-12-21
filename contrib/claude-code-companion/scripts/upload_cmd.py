#!/usr/bin/env python3
"""The /upload command's upload (moved out of commands/upload.md for
GitHub #1227, so the model can run it again with a call ticket).

Usage: upload_cmd.py [--ticket-stdin] <arguments file>
"""
import sys, os, json, base64, shlex, urllib.request, urllib.error

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import vornik_ticket  # noqa: E402  (GitHub #1227)

ARGS_FILE, TICKET_MODE = vornik_ticket.split_argv(sys.argv)

# TLS context (GitHub #1202): Python's default store, or, when that store is
# empty (a python.org build on macOS that never ran Install Certificates),
# certifi or a system CA bundle. Verification is never turned off.
_tls = None
_tls_root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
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

# ---------- parse args ----------
# The prompt arrives via a file written by a single-quoted heredoc, so the
# shell never parses quotes, parens, or em-dashes inside it. (2026-06-26 bug:
# a raw ARGUMENTS value interpolated inside a double-quoted shell word broke
# the command with a shell syntax error before Python ran.) shlex then splits
# the reconstructed argument line exactly as a shell word-split would, so the
# documented workflow / quoted-prompt / paths shape still works.
try:
    with open(ARGS_FILE, encoding="utf-8") as _fh:
        raw_args = _fh.read()
except OSError as e:
    print(f"error: cannot read arguments file — {e}")
    sys.exit(1)
try:
    tokens = shlex.split(raw_args)
except ValueError as e:
    print(f"error: failed to parse arguments — {e}")
    print('usage: /upload <workflow-id> "<prompt>" [--scope <token>] <path1> [...]')
    sys.exit(1)
if len(tokens) < 3:
    print('error: need at least <workflow-id> "<prompt>" <path>')
    print('usage: /upload <workflow-id> "<prompt>" [--scope <token>] <path1> [...]')
    sys.exit(1)

# Positional shape: <workflow> <prompt> [flags...] <paths...>
# Flags accepted: --scope <token>
workflow, prompt = tokens[0], tokens[1]
i = 2
scope_arg = None
paths = []
while i < len(tokens):
    t = tokens[i]
    if t == "--scope":
        if i + 1 >= len(tokens):
            print("error: --scope requires a value")
            sys.exit(1)
        scope_arg = tokens[i + 1]
        i += 2
        continue
    paths.append(t)
    i += 1
if not paths:
    print("error: at least one file path is required")
    sys.exit(1)

# ---------- repo_scope resolution ----------
# Mirrors hooks/session-start.sh so the slash command behaves the same
# as recall()/remember()/delegate() do at session start:
#   1. explicit --scope wins
#   2. else $VORNIK_REPO_SCOPE (operator pin)
#   3. else auto-detect from the git remote.origin.url of the repository
#      that holds ALL the files, when they share one; otherwise of the cwd
#   4. else repo toplevel basename (local-only repo)
#   5. else NO scope: neither the files nor the cwd are in a git repository.
#      repo_scope is omitted and the daemon applies the key's default scope,
#      else project-wide. A folder name is not a repository identity: this
#      tier used to be the cwd's basename and minted a scope per scratch
#      directory (GitHub #385, LLD 21 "Repository scope outside a git
#      repository").
# Step 3 looks at the files first (memory rollback x supersession design,
# amendment 2026-09-26): uploads run from a helper directory outside any
# repository were scoped with that directory's name, and scoped recall could
# not see them. Files from several repositories are legitimate here (a review
# of a diff plus a design), so this command falls back to the cwd rather than
# refusing; /rag-ingest, which records document identity, refuses instead.
def files_repo():
    import subprocess
    tops = set()
    for p in paths:
        # Real paths, as /rag-ingest uses: a symlinked directory must not
        # make one repository look like two.
        d = os.path.dirname(os.path.realpath(os.path.expanduser(p)))
        try:
            out = subprocess.run(
                ["git", "-C", d, "rev-parse", "--show-toplevel"],
                capture_output=True, text=True, timeout=2, check=False,
            )
            top = out.stdout.strip() if out.returncode == 0 else ""
        except (subprocess.SubprocessError, FileNotFoundError, OSError):
            top = ""
        tops.add(os.path.realpath(top) if top else "")
    if len(tops) == 1 and "" not in tops:
        return tops.pop()
    return None

def resolve_scope():
    if scope_arg is not None:
        return scope_arg.strip()
    env_pin = os.environ.get("VORNIK_REPO_SCOPE", "").strip()
    if env_pin:
        return env_pin
    import subprocess
    git_cwd = files_repo()
    try:
        out = subprocess.run(
            ["git", "config", "--get", "remote.origin.url"],
            capture_output=True, text=True, timeout=2, check=False, cwd=git_cwd,
        )
        url = out.stdout.strip()
    except (subprocess.SubprocessError, FileNotFoundError):
        return ""
    if not url:
        # No remote — fall back to repo basename for the rare local-only
        # case; no scope when this isn't a git repo at all (GitHub #385).
        # Mirrors session-start.sh's resolve_repo_scope.
        try:
            top = subprocess.run(
                ["git", "rev-parse", "--show-toplevel"],
                capture_output=True, text=True, timeout=2, check=False, cwd=git_cwd,
            )
            return os.path.basename(top.stdout.strip()) if top.returncode == 0 else ""
        except (subprocess.SubprocessError, FileNotFoundError):
            return ""
    # Normalise to the token shape session-start.sh produces.
    for suf in (".git",):
        if url.endswith(suf):
            url = url[:-len(suf)]
    # Strip scheme first so any embedded "user@" sits at the start.
    for pre in ("https://", "http://", "ssh://"):
        if url.startswith(pre):
            url = url[len(pre):]
    # Then strip any "<user>@" prefix — covers git@, gitlab@,
    # https://user@host shapes, and any future provider that ships a
    # different username convention. The "@" must come before the
    # first ":" or "/" to actually be a user separator (otherwise it's
    # inside the path).
    at_idx = url.find("@")
    if at_idx > 0:
        first_sep = min(
            (i for i in (url.find(":"), url.find("/")) if i != -1),
            default=-1,
        )
        if first_sep == -1 or at_idx < first_sep:
            url = url[at_idx + 1:]
    # host:user/repo → host/user/repo
    if ":" in url and "/" not in url.split(":", 1)[0]:
        url = url.replace(":", "/", 1)
    return url

repo_scope = resolve_scope()

# ---------- read + encode files ----------
# Companion MCP body limit is 1 MiB (companion_mcp.go: companionMCPMaxBodyBytes).
# Base64 inflates 1.33x; leave ~25% headroom for JSON envelope, prompt, etc.
SOFT_LIMIT_BYTES = 600 * 1024

files = []
total_bytes = 0
seen_names = {}
for p in paths:
    p_abs = os.path.abspath(os.path.expanduser(p))
    if not os.path.exists(p_abs):
        print(f"error: path does not exist: {p}")
        sys.exit(1)
    if not os.path.isfile(p_abs):
        print(f"error: not a regular file (directories not supported in v1): {p}")
        sys.exit(1)
    try:
        with open(p_abs, "rb") as fh:
            data = fh.read()
    except OSError as e:
        print(f"error: cannot read {p}: {e}")
        sys.exit(1)
    total_bytes += len(data)
    # Two files with one basename would land on one path in the agent's
    # workspace, and the daemon refuses that (GitHub #678): prefix the parent
    # directory of the second, as /rag-ingest does.
    base = os.path.basename(p_abs)
    if base in seen_names:
        base = os.path.basename(os.path.dirname(p_abs)) + "__" + base
    seen_names[base] = True
    files.append({
        "name": base,
        "content": base64.b64encode(data).decode("ascii"),
    })

if total_bytes > SOFT_LIMIT_BYTES:
    print(f"error: total file size {total_bytes:,} bytes exceeds the {SOFT_LIMIT_BYTES:,}-byte")
    print("soft limit (companion MCP caps the JSON body at 1 MiB; base64 inflates 1.33x).")
    print("Either trim the file set or upload in batches across multiple /upload calls.")
    sys.exit(1)

# ---------- env: daemon URL + auth ----------
# Credentials (GitHub #1227): the key or sign-in, else a one-use call ticket
# the model fetches with call_ticket and pipes into a second run.
url_base, token = vornik_ticket.credentials("upload", os.path.abspath(__file__), ARGS_FILE, TICKET_MODE)
url = url_base + "/api/v1/mcp/companion"

# ---------- JSON-RPC call to the companion delegate tool ----------
delegate_args = {
    "workflow": workflow,
    "prompt": prompt,
    "inputArtifacts": files,
    # Skip auto-extract on upload — the workflow we're delegating to
    # is itself an ingest path. Auto-extract would chunk + ingest the
    # file at upload time AND mark it as already-extracted, which
    # makes the agent skip staging the raw file (see B-10 backlog).
    # The right default for a file-upload-then-workflow shape.
    #
    # Since T-8f69 (2026-07-25) the daemon also derives this from the
    # target workflow's require_input_artifacts, so /upload is correct
    # even against an older daemon AND against a workflow that doesn't
    # declare the flag. Keep it explicit: it is never downgraded.
    "skip_auto_extract": True,
}
if repo_scope:
    delegate_args["repo_scope"] = repo_scope

body = {
    "jsonrpc": "2.0",
    "id": 1,
    "method": "tools/call",
    "params": {"name": "delegate", "arguments": delegate_args},
}
# The plugin names itself: Cloudflare (error 1010) refuses Python's default
# "Python-urllib" signature, which blocked every call behind it (GitHub #628).
# Keep the version equal to plugin.json; scripts/user_agent_test.sh checks it.
VORNIK_UA = "vornik-companion/0.55.0 (claude-code)"
req = urllib.request.Request(
    url,
    data=json.dumps(body).encode("utf-8"),
    headers={
        "Authorization": f"Bearer {token}",
        "Content-Type": "application/json",
        "User-Agent": VORNIK_UA,
    },
)
try:
    with urllib.request.urlopen(req, timeout=30, context=_tls) as resp:
        raw = resp.read()
except urllib.error.HTTPError as e:
    print(f"error: daemon returned HTTP {e.code}")
    if TICKET_MODE:  # GitHub #1227
        _hint = vornik_ticket.rejected_ticket(e.code)
        if _hint:
            print(_hint)
    else:
        try:  # the fix for a rejected key, shared by the commands (#1198)
            import vornik_auth_hint
            _hint = vornik_auth_hint.rejected(e.code)
            if _hint:
                print(_hint)
        except ImportError:
            pass
    msg = e.read().decode("utf-8", errors="replace")[:500]
    print(f"  body: {msg}")
    sys.exit(1)
except urllib.error.URLError as e:
    print(f"error: cannot reach vornik daemon at {url} — {e.reason}")
    sys.exit(1)

# ---------- unwrap the JSON-RPC envelope ----------
try:
    rpc = json.loads(raw)
except json.JSONDecodeError as e:
    print(f"error: daemon response is not valid JSON ({e}): {raw[:200]!r}")
    sys.exit(1)
if "error" in rpc:
    print(f"error: JSON-RPC error from daemon: {rpc['error']}")
    sys.exit(1)
result = rpc.get("result", {})
if result.get("isError"):
    text = (result.get("content") or [{}])[0].get("text", "<no text>")
    print(f"error: delegate tool reported failure: {text}")
    sys.exit(1)
content = result.get("content") or []
if not content or "text" not in content[0]:
    print(f"error: malformed delegate response: {raw[:300]!r}")
    sys.exit(1)
try:
    inner = json.loads(content[0]["text"])
except json.JSONDecodeError:
    # Older daemon versions may return plain text; pass through verbatim.
    print(content[0]["text"])
    sys.exit(0)

# ---------- success ----------
print(f"Uploaded {len(files)} file(s), {total_bytes:,} bytes total.")
scope_msg = f" (repo_scope={repo_scope!r})" if repo_scope else " (no repo_scope)"
print(f"Delegated to workflow={workflow!r} on project={inner.get('project', '?')!r}{scope_msg}.")
print(f"task_id: {inner.get('task_id')}")
print(f"status:  {inner.get('status')}")
hint = inner.get("eta_hint")
if hint:
    print(f"next:    {hint}")
