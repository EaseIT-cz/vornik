"""The repo scope of a git remote address, for /upload and /rag-ingest.

The same rule as resolve_repo_scope in hooks/session-start.sh and as the
daemon's internal/memoryscope NormalizeRemote: change them together (LLD 21,
"A credential in the clone address").
"""


def normalize_remote(url):
    """https://github.com/X/Y.git and git@github.com:X/Y give github.com/X/Y."""
    if url.endswith(".git"):
        url = url[:-len(".git")]
    for scheme in ("https://", "http://", "ssh://"):
        if url.startswith(scheme):
            # user:token@ before the host. The credential must not become part
            # of a scope, which is sent to Vornik (GitHub #1294). The host
            # follows the LAST "@": a password may hold one.
            host, slash, path = url[len(scheme):].partition("/")
            url = host.rpartition("@")[2] + slash + path
    # Without a scheme (git@host:path): strip "<user>@" only when the "@"
    # comes before the first ":" or "/"; otherwise it is inside the path.
    user, at, rest = url.partition("@")
    if at and user and ":" not in user and "/" not in user:
        url = rest
    # host:user/repo becomes host/user/repo.
    if ":" in url and "/" not in url.split(":", 1)[0]:
        url = url.replace(":", "/", 1)
    return url
