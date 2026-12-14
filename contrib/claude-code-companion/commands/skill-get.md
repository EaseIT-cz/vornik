---
description: Fetch one vornik knowledge skill's full body
allowed-tools: mcp__plugin_vornik-companion_vornik__skill_get
argument-hint: <skill name or id>
---

# Get a vornik knowledge skill

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

The user wants the full body of: **$ARGUMENTS**

Call `skill_get` with either `id`, or `name` + `repo_scope`
(names are unique only within a scope, so a bare name resolves against the
key's scope). Render the body verbatim so the user can read or apply the
procedure. If not found, say so and offer `/skill-search`.

If the response says `this key lacks skill_read`, surface it verbatim.
