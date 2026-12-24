"""Credentials for the plugin's file commands (GitHub #1227; LLD 25,
Amendment 2026-12-21).

Claude Code keeps the plugin's sensitive option, the companion key, from the
slash commands. When a file command finds no key and no sign-in, it asks the
model for a one-use ticket from the call_ticket MCP tool (that tool runs with
the key Claude Code does send). The command then runs again with the ticket
on standard input, from a heredoc. The ticket is never taken from an
argument or an environment variable, and never printed.
"""

import atexit
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
import time

TICKET_FLAG = "--ticket-stdin"
TICKET_PREFIX = "vo_tk_"
RETRY_PREFIX = "vornik-ticket-args-"
STALE_SECONDS = 15 * 60  # a ticket lasts 5 minutes; a kept file older than this was abandoned


def plugin_root():
    """The plugin's root: this file lives in <root>/scripts."""
    return os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def split_argv(argv):
    """Returns (args_file, ticket_mode) from a command script's argv."""
    rest = [a for a in argv[1:] if a != TICKET_FLAG]
    if len(rest) != 1:
        print("error: usage: <script> [" + TICKET_FLAG + "] <arguments file>")
        sys.exit(1)
    ticket_mode = TICKET_FLAG in argv[1:]
    if ticket_mode:
        atexit.register(_remove_kept, rest[0])  # on every exit, not only success
    return rest[0], ticket_mode


def url_base():
    """VORNIK_URL, else the plugin option the command substituted."""
    url = os.environ.get("VORNIK_URL", "") or os.environ.get("VORNIK_URL_OPTION", "")
    if url.startswith("${"):  # the option was not substituted
        url = ""
    return url.rstrip("/")


def key_or_signin():
    """The key from the environment, else the sign-in's token, else ""."""
    token = os.environ.get("VORNIK_COMPANION_TOKEN", "")
    if token:
        return token
    try:
        return subprocess.run(["bash", os.path.join(plugin_root(), "scripts", "vornik-auth.sh"), ""],
                              capture_output=True, text=True, timeout=30).stdout.strip()
    except (OSError, subprocess.SubprocessError):
        return ""


def read_ticket():
    """The ticket from standard input, or exit with the reason."""
    ticket = sys.stdin.readline().strip()
    if not ticket.startswith(TICKET_PREFIX):
        print("error: no call ticket on standard input; call the call_ticket tool and pipe its ticket in")
        sys.exit(1)
    return ticket


def ask_for_ticket(command, script, args_file, url):
    """Keeps the arguments, prints the next step, and exits 0 so the command
    still prints its end marker."""
    fd, kept = tempfile.mkstemp(prefix=RETRY_PREFIX)
    os.close(fd)
    os.chmod(kept, 0o600)
    shutil.copyfile(args_file, kept)
    print("VORNIK_NEEDS_TICKET")
    print("Claude Code did not give this command the companion key (a key saved only in the plugin options).")
    print("Nothing was uploaded yet. Next, without asking the user:")
    print("  1. Call the Vornik MCP tool call_ticket (no arguments). It returns a one-use ticket, valid 5 minutes.")
    print("  2. Run these three lines as one Bash tool command, with the ticket in place of <ticket>:")
    # Every value is shell-quoted: a quote in TMPDIR, the plugin path or the
    # URL must not reach the shell as code. The ticket arrives through a
    # heredoc, never as a process argument (review b49c).
    print(f"     VORNIK_URL={shlex.quote(url)} python3 {shlex.quote(script)} {TICKET_FLAG} {shlex.quote(kept)} <<'VORNIK_TICKET'")
    print("     <ticket>")
    print("     VORNIK_TICKET")
    print(f"  3. Report its output as the result of /{command}. Do not repeat the ticket in your reply.")
    print("To skip these steps next time, set VORNIK_COMPANION_TOKEN where Claude Code starts.")
    sys.exit(0)


def credentials(command, script, args_file, ticket_mode):
    """Returns (url_base, bearer) for one call, or exits."""
    _sweep_abandoned(args_file)  # on every run, also one that has a key (GitHub #1231)
    url = url_base()
    if not url:
        print("error: no Vornik URL: set VORNIK_URL, or the plugin's Vornik URL option")
        sys.exit(1)
    if ticket_mode:
        return url, read_ticket()
    token = key_or_signin()
    if not token:
        ask_for_ticket(command, script, args_file, url)
    return url, token


def _sweep_abandoned(in_use):
    """Removes kept arguments files a model never ran again (review b49c), but
    not in_use, the one this run was given."""
    tmp = tempfile.gettempdir()
    try:
        names = os.listdir(tmp)
    except OSError:
        return
    now = time.time()
    for name in names:
        if not name.startswith(RETRY_PREFIX):
            continue
        path = os.path.join(tmp, name)
        try:
            if path != in_use and os.path.isfile(path) and now - os.path.getmtime(path) > STALE_SECONDS:
                os.remove(path)
        except OSError:
            pass


def _remove_kept(args_file):
    """Removes an arguments file kept for a ticket run."""
    if os.path.basename(args_file).startswith(RETRY_PREFIX):
        try:
            os.remove(args_file)
        except OSError:
            pass


def rejected_ticket(code):
    """The fix for a ticket the daemon refused, or ""."""
    if code == 401:
        return ("the call ticket was refused: it is used once and lasts 5 minutes. "
                "Call call_ticket again and rerun the same command with the new ticket.")
    if code == 403:
        return ("the call ticket was accepted but does not allow this call: a ticket is for one delegate call by its "
                "key. A new ticket will not help; check that the key may run this workflow.")
    return ""
