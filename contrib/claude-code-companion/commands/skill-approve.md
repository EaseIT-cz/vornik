---
description: Approve a draft vornik knowledge skill, promoting it to active (the human gate)
allowed-tools: mcp__plugin_vornik-companion_vornik__skill_approve, mcp__plugin_vornik-companion_vornik__skill_get
argument-hint: <skill id>
---

# Approve a vornik knowledge skill

Vornik's tools are named here by their bare name (`recall`, `delegate`,
and so on). Call them on a Vornik server this session has, in this order:
this plugin's (`mcp__plugin_vornik-companion_vornik__recall` and so on),
then one you added directly, then a provider's connector, such as a
claude.ai one, only when there is no direct one. A Vornik admin connection
(one offering `describe_installation`) is only for setting Vornik up, never
for memory or delegation.

The user wants to approve skill: **$ARGUMENTS**

This is the human gate — approving promotes a `draft` to `active`, after which
it is injected into swarm roles and served to clients. Before approving,
consider pulling the body with `skill_get` so the user reviews
exactly what they're sanctioning (approval binds to the body hash).

Call `skill_approve` with `id=$ARGUMENTS`. Report the new
maturity and the returned `body_sha256`.

If the response says `this key lacks skill_admin`, surface it verbatim; the
operator-side fix is `vornikctl companion grant --skill-admin`. Approval is a
deliberately privileged action — only an operator-blessed key can do it.
