---
description: List vornik knowledge skills for review (by maturity)
allowed-tools: mcp__plugin_vornik-companion_vornik__skill_list
argument-hint: [maturity: draft|active|trusted|retired]
---

# List vornik knowledge skills

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

The user wants to review the project's knowledge skills: **$ARGUMENTS**

Call `skill_list`. Pass `maturity` when the user asks for a
specific state (e.g. `draft` to see what's awaiting approval). Optional
`repo_scope` / `domain` / `limit`. Render as a table:
`name | maturity | version | description`. When listing drafts, remind the
user they can approve with `/skill-approve <id>` (needs a `skill_admin` key).

If the response says `this key lacks skill_read`, surface it verbatim.
