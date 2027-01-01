---
description: Bulk-ingest local files into vornik's project RAG memory via the companion-rag-ingest workflow, without burning client tokens on file content
allowed-tools: Bash
argument-hint: "[--scope <token>] [--tag <label>] [--max-file-bytes <n>] <path1> [path2 ...]"
---

# Bulk-ingest local files into vornik RAG memory

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

The user wants to deposit local file content into the project's RAG
memory at scale — the synchronous `remember()` MCP tool caps at 64 KiB
per call and burns CLIENT tokens, so this slash command stages each
file as an `inputArtifact` (base64 POST, below) and delegates the
`companion-rag-ingest` workflow, which lands chunks through the full
`IngestText` pipeline (gate stack, embedding, classifier).

The base64 POST means the file bytes never enter THIS (client) model's
token stream — you only see a `task_id`. As of the 2026-06-11 workflow
rewrite the ingest is **deterministic and agent-free**: the
`companion-rag-ingest` workflow has no agent step, and the executor's
`handleSuccess` hook ingests each staged input artifact directly by ID
through the `IngestText` pipeline (`ingest_input_artifacts: true`). This
removed the LLM from the copy loop entirely — a weak `rag-ingester`
model used to claim it had copied files it never wrote (round-tripping
large files through its context, or hallucinating success), which made
ingests fail and forced operators to retry or "try a different tool"
(the 260 KiB CHANGELOG that failed 6×). File size and model quality are
now irrelevant to whether the copy lands.

- The only hard ceiling is the **600 KiB total MCP body** (base64
  inflates raw bytes ~1.33x). A `--max-file-bytes <n>` per-file sanity
  cap (default 512 KiB) is also enforced; raise it if you have a single
  large doc under the total cap.
- **One doc per task** is still reasonable hygiene for large/multi-file
  sets — it isolates a transient failure (network, store) to one file
  rather than the whole batch — but the per-file copy is no longer a
  failure source.

User's arguments: `$ARGUMENTS`

The shell may print a warning that a here-document was ended by the end of the
file. It is expected: the arguments come last, and no line in them can end the
block (GitHub #1723).

```!
[ -n "${BASH_VERSION:-}${ZSH_VERSION:-}" ] || { echo "error: this command needs bash or zsh"; exit 1; }
ARGS_FILE="$(mktemp "${TMPDIR:-/tmp}/vornik-ragingest-args.XXXXXX")"
trap 'rm -f "$ARGS_FILE"' EXIT
{
VORNIK_TEXT="$(cat)"
if [ "${VORNIK_TEXT%VORNIK_ARGS_END}" = "$VORNIK_TEXT" ]; then
echo "error: the arguments were cut (a line of three backticks ends this block); nothing was sent"
else
printf '%s\n' "${VORNIK_TEXT%VORNIK_ARGS_END}" >"$ARGS_FILE"
VORNIK_URL_OPTION='${user_config.vornik_url}' python3 "${CLAUDE_PLUGIN_ROOT}/scripts/rag_ingest_cmd.py" "$ARGS_FILE"
fi
} <<'this warning is expected: the text below is data,
and no line of it can end this block'
$ARGUMENTS
VORNIK_ARGS_END
```

## What just happened

The bash above already did the upload + delegate end-to-end. Read the
output and report back to the user with:

- The `task_id` (so they can poll it).
- A one-line summary of what was queued (file count + tag).
- The next step (`/status <task_id>` if they want to poll;
  otherwise the SessionStart hook will surface the ingest digest next
  time).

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
