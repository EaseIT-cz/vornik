---
description: List your outstanding vornik delegations
allowed-tools: mcp__plugin_vornik-companion_vornik__list
---

# Peek at outstanding vornik tasks

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

Call the `list` tool to fetch every companion task this key has
delegated in the last 14 days. Render the result as a compact table with
columns: `task_id`, `status`, `workflow`, `created_at`.

If `$ARGUMENTS` is a known status (QUEUED, RUNNING, COMPLETED, FAILED,
CANCELLED), pass it as the `status` filter. Otherwise list everything.

After rendering, point the user at the next step:
- If anything is COMPLETED but they haven't pulled the result yet,
  suggest `/result <task_id>`.
- If everything is in flight, just say "all in flight; nothing to pull
  yet."
