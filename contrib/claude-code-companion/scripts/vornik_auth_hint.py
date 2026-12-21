"""What to do when Vornik rejects the companion key (GitHub #1198).

Field report, 2026-12-21: /upload answered "daemon returned HTTP 401" while the
claude.ai connector worked, and the agent offered to paste a 20 KB base64 file
through its own output instead. The slash commands share this one text, which
names the fix and the shell-profile trap, and never prints the key.
"""

import os


def rejected(code):
    """The advice for an HTTP status from Vornik, or "" when it is not a refusal of the key."""
    if code not in (401, 403):
        return ""
    url = os.environ.get("VORNIK_URL", "").rstrip("/") or "your Vornik"
    return (
        f"Vornik at {url} rejected this session's companion key (HTTP {code}).\n"
        "Fix, then start a new Claude Code session:\n"
        "  - run `vornikctl companion login` and set the plugin option Sign-in method to signin, or\n"
        f"  - create a key at {url}/ui/companion (Manage, Connect an assistant) and save it in /plugin.\n"
        "A VORNIK_URL or VORNIK_COMPANION_TOKEN in your shell profile (for example ~/.bashrc)\n"
        "overrides the plugin options: remove it to use the saved ones.\n"
        "Do not paste file content through the conversation instead; a provider connector's\n"
        "tools still work for small calls."
    )
