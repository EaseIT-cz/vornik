---
description: Reject or retire a vornik knowledge skill
allowed-tools: mcp__plugin_vornik-companion_vornik__skill_reject
argument-hint: <skill id> [reason]
---

# Reject / retire a vornik knowledge skill

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

The user wants to reject or retire skill: **$ARGUMENTS**

Call `skill_reject` with `id` (and an optional `reason`). This
retires the skill: terminal for a draft, or a revocation for an active/trusted
one — after which it no longer injects or surfaces in search.

If the response says `this key lacks skill_admin`, surface it verbatim
(`vornikctl companion grant --skill-admin`).
