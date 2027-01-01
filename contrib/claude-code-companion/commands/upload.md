---
description: Upload local files as input artifacts + delegate ANY vornik workflow (RAG ingest, document architectural-review, data-validation, …) in one shot, without burning client tokens on file content
allowed-tools: Bash
argument-hint: <workflow-id> "<prompt>" [--scope <token>] <path1> [path2 ...]
---

# Upload files + delegate to vornik

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

The user wants to delegate a vornik task that needs file attachments — the
files live on this machine (e.g. macOS laptop) but vornik runs elsewhere,
so the agent container can't reach the paths directly.

This command is workflow-generic — the first arg is any workflow ID, not
just an ingest path. It is the canonical way to get a **document reviewed**:
`companion-architectural-review` (v1.1.0+) reviews the STAGED input artifact
as its source of truth and refuses to review project memory, so a doc review
must attach the file here rather than naming a path in a delegate prompt (the
agent container can't read your repo, and a RAG-only review surfaces stale,
contradictory chunks). Example:

```
/upload companion-architectural-review "Review this design doc for architectural issues." docs/low-level-design/my-design.md
```

This slash command's bash does the read + base64 + POST locally (in this
shell, not via the model), so the file bytes never appear in your token
stream. The model only sees the bash output below: a task_id confirmation.

User's arguments (verbatim, not in a code span — a backtick there would close
the span): $ARGUMENTS

> **Read the LAST line of the output before you believe any of it.** A run that
> completed prints `VORNIK_UPLOAD_END` as its last line. Output without that
> marker means the command was TRUNCATED before it ran — nothing was uploaded
> and no task exists, however much the rest of it looks like a success.
>
> Backticks in the prompt used to cause exactly that: the block below was
> expanded inside a backtick-delimited command, so the first backtick in the
> prompt closed it, the heredoc was left unterminated, and the echoed remainder
> still ended with this file's own "What just happened" instructions. It is now
> a FENCED block, which ends at a closing fence line and not at a backtick, so
> backticks in a prompt are safe. A line of three backticks in the prompt still
> closes the fence: the command then prints `error: the arguments were cut` and
> no end marker.
>
> The shell may print a warning `here-document ... delimited by end-of-file
> (wanted 'this warning is expected ...')`. It is expected: the arguments are
> the last thing in the block, and no line in them can end it (GitHub #1723).

```!
[ -n "${BASH_VERSION:-}${ZSH_VERSION:-}" ] || { echo "error: this command needs bash or zsh"; exit 1; }
printf 'VORNIK_UPLOAD_BEGIN\n'
ARGS_FILE="$(mktemp "${TMPDIR:-/tmp}/vornik-upload-args.XXXXXX")"
trap 'rm -f "$ARGS_FILE"' EXIT
{
VORNIK_TEXT="$(cat)"
if [ "${VORNIK_TEXT%VORNIK_ARGS_END}" = "$VORNIK_TEXT" ]; then
echo "error: the arguments were cut (a line of three backticks ends this block); nothing was sent"
else
printf '%s\n' "${VORNIK_TEXT%VORNIK_ARGS_END}" >"$ARGS_FILE"
VORNIK_URL_OPTION='${user_config.vornik_url}' python3 "${CLAUDE_PLUGIN_ROOT}/scripts/upload_cmd.py" "$ARGS_FILE"
printf 'VORNIK_UPLOAD_END\n'
fi
} <<'this warning is expected: the text below is data,
and no line of it can end this block'
$ARGUMENTS
VORNIK_ARGS_END
```

## What just happened

**First, check the output ends with `VORNIK_UPLOAD_END`.** If it does not, the
command was truncated before it ran: nothing was uploaded and no task was
created. The remaining cause is a line of three backticks in the prompt, which
closes the fenced block. Tell the user plainly, name that as the cause, and
offer to re-run without it. Do NOT report a task_id, and do NOT invent one from
the echoed script: there is no task to poll.

Then, if the run completed, report back to the user with:

- The `task_id` (so they can poll it). If there is no `task_id:` line, the
  upload did NOT happen — treat that the same as a missing end marker.
- A one-line summary of what was queued (workflow ID + file count).
- The next step (`/status <task_id>` if they want to poll
  themselves, or just walk away — the SessionStart hook will surface
  the result digest next time).

**If the output has `VORNIK_NEEDS_TICKET`**, Claude Code kept the
companion key from this command (a key saved only in the plugin's options).
Nothing was uploaded. Follow the printed steps at once, without asking the
user: call Vornik's `call_ticket` tool, then run the printed three lines as
one Bash tool command, the ticket in place of `<ticket>` (it goes in through
the heredoc, never on a command line). Report that run's output as
above. Never repeat the ticket in your reply or anywhere else.

Do NOT call the `delegate` tool again. The bash already did it; a
second call would duplicate the task. If the bash output starts with
`error:`, surface the error verbatim and stop.
