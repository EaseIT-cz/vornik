---
description: Pull the final result of a completed vornik task into context
allowed-tools: mcp__plugin_vornik-companion_vornik__result, mcp__plugin_vornik-companion_vornik__status
argument-hint: <task_id>
---

# Pull a vornik task's result

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

The user wants the final output of task `$ARGUMENTS` pulled into your
context window.

Call `result` with `task_id=$ARGUMENTS`. Branch on the shape:

- **`complete: false`** — the task hasn't finished yet. Show the current
  status from the result and suggest the user retry in a bit, or use
  `/status $ARGUMENTS` for the live read.
- **`complete: true`** — the task is terminal. The `artifacts` array
  carries the task's output documents inline: one entry per artifact
  with `name`, `artifact_id`, and `content` (the body). Summarize the
  key findings for the user — don't dump the raw artifact unless they
  ask; distill it.
  - An entry with `truncated: true` means the inline budget (64 KiB
    across all artifacts) cut the body short — say so, and offer to
    delegate a `companion-report-summarize` run on the task if the
    user needs the rest distilled.
  - An entry with `content_error` could not be read server-side;
    surface the error.
  - (Pre-2026-06-07 daemons returned an `artifacts_url` instead —
    that REST surface is NOT reachable with a companion key; if you
    see that shape, tell the user to upgrade the daemon.)

If `last_error` is present, lead with that — the host LLM (you) is in a
better position to suggest a recovery than the vornik agent was.
