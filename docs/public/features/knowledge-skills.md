# Knowledge skills

!!! note "Community Edition"

    The knowledge-skill store, capture, approval over Telegram or Slack, and
    injection into swarm roles are in the free **Community Edition**. The
    web-UI review inbox is an Enterprise convenience.

A **knowledge skill** is a reusable procedure: a troubleshooting flow, a
non-obvious fix, a deploy-and-verify sequence. It is captured once, then
applied by later agent runs. Its shape is `SKILL.md`: a short frontmatter and
a Markdown body an agent reads and follows.

Vornik's daemon owns the skills. Any client (Claude Code, Codex, a claude.ai
or chatgpt.com connector) can propose one; once approved, it is served to
your swarm roles and to every companion client. Two things are different:

- `SWARM-SKILL.md` **capability skills** package a workflow and its roles,
  and you install them.
- **Project memory** holds facts; skills hold procedures. They share no
  storage.

Vornik also ships **built-in skills**: the procedures its plugins carry, such
as troubleshooting Vornik or reporting a problem. See [Built-in
skills](#built-in-skills).

## The loop

```
propose (draft) → operator approves → active → injected into roles → matures on use
```

1. **Propose.** A draft comes from one of three places:
   - you: `/skill-propose` in Claude Code, or the `skill_propose` tool in
     any other client;
   - your companion session, on its own, when you and the model work out
     something durable and reusable. Vornik never sees your transcript, only
     the proposal;
   - a completed swarm task: a lightweight distiller reviews it and proposes
     a draft when it finds reusable know-how.

   Every proposal lands as a **draft** and has no effect on its own. A proposal
   that holds a password, key or token is refused and not stored (since
   2027.1.0); the answer names the field and the kind of secret. Write a
   placeholder such as `<token>` or a variable such as `$TOKEN` instead.
   `vornikctl secrets scan-history` reports skills stored earlier that hold one
   (since 2027.1.1, PostgreSQL only). It does not change them: replace the secret
   where it was issued, then retire the skill.

2. **Approve.** An operator approves or rejects each draft. Approving
   activates it; rejecting retires it. Nothing activates automatically,
   because an active skill reaches swarm roles as trusted guidance.

3. **Inject.** When a task runs, the active and trusted skills relevant to
   each role are added to that role's context.

4. **Mature.** A skill that keeps helping is promoted from `active` to
   `trusted`. One that keeps being corrected, or goes unused, decays to
   `retired`. Promotion and decay never activate anything; they only reorder
   approved skills.

## Approving skills

Every surface applies the same decision:

- **Telegram** (Community Edition). A periodic "N skills to review" message
  carries **Approve** and **Reject** buttons; no key is involved. It goes to
  the administrators among the people in `telegram.allowed_users`: a person whose linked account is an administrator's,
  or, without a linked account, whose entry in `telegram.allowed_users` is
  `true` or `*`. A person admitted for some projects does not review skills.
- **Companion command.** `/skill-list maturity=draft` lists pending drafts;
  `/skill-approve <id>` approves one. It needs a key with `skill_admin`.
- **Web UI (Enterprise).** **Manage → Skills** (`/ui/admin/skills`) browses
  skills across all projects, by maturity (Pending review, Active, Trusted,
  Retired, All), with usage counters. Drafts carry Approve and Reject; every
  skill carries Make global and Make project-only; active and trusted skills
  can be retired.

## Client tools

Claude Code offers these as `/skill-*` commands; every other client calls
them as MCP tools.

| Tool | Purpose | Capability |
|---|---|---|
| `skill_propose` | propose a draft | `skill_write` |
| `skill_search` | find built-in skills, and the project's active and trusted skills | none for built-ins; `skill_read` for project skills |
| `skill_get` | read one skill's full body | none for a built-in; `skill_read` for a project skill |
| `skill_list` | list the project's skills by maturity | `skill_read` |
| `skill_approve` | promote a draft to active | `skill_admin` |
| `skill_reject` | retire a skill | `skill_admin` |
| `skill_set_global` | set or clear cross-project reach | `skill_admin` |

## Built-in skills

The Claude Code and Codex plugins carry Vornik's own procedures as skills. A
client connected only through a claude.ai or chatgpt.com connector installs
no plugin, so the daemon serves the same texts as **built-in skills**:

| id | use it when |
|---|---|
| `builtin:configure-vornik` | changing a deployment: projects, swarms, workflows, models, secrets, channels |
| `builtin:delegate` | deciding whether and how to send work to a Vornik workflow |
| `builtin:develop-with-memory` | changing code in a repository whose memory is in Vornik |
| `builtin:knowledge` | capturing or finding a knowledge skill |
| `builtin:report-problem` | reporting a Vornik bug as an anonymised issue the user reviews first |
| `builtin:troubleshoot-vornik` | Vornik is down, degraded, or a task failed |
| `builtin:validate-install` | checking an install or upgrade, read-only |
| `builtin:vornik-admin` | setting up automations with the admin tools |
| `builtin:vornik-docs` | answering how a feature, key or command works, from the docs |

- **Every key can read them.** They are product documentation, not project
  data, so they need no `skill_read`. A key without `skill_read` sees only
  built-ins in `skill_search`, nothing of the project's skills.
- **The index comes with the connection.** Vornik's server instructions list
  the built-ins a key's role uses, one line each, so the assistant knows
  which to read. The bodies are fetched on demand with `skill_get`.
- **A broker-project key gets none.** It serves one request and is offered
  only the tools its broker skill uses.
- **They never inject into swarm roles** and do not appear in `skill_list`
  or the review inbox.

The same texts reach every way of connecting: the plugins, a connector, the
stdio bridge, or a direct MCP URL with your own key.

## Cross-project (global) skills

A knowledge skill is **project-scoped** by default: it injects only into its
home project's roles. A **global** skill injects into every project's roles,
so a procedure captured once (for example in your `companion-<you>` project)
reaches your autonomy roles everywhere.

- **Create one global:** `skill_propose` with `global: true`. The flag is
  honoured only when the skill is created.
- **Change an existing skill's reach** from any of three surfaces. Each
  flips the same flag and leaves the skill's maturity alone:
    - **Companion:** `/skill-set-global <id>` in Claude Code, or the
      `skill_set_global` tool.
    - **CLI:** `vornikctl knowledge set-global <id>` and
      `vornikctl knowledge set-project <id>`.
    - **Web UI (Enterprise):** **Make global** and **Make project-only** in
      **Manage → Skills**.

An approved global skill fires in every project, so every review surface
labels a global draft **"affects ALL projects"**. Making a skill global needs
`skill_admin` and works only on a skill in the key's own project. Other
skills stay in their project.

## Capabilities and access

Three capabilities gate a companion key's access to project skills:
`skill_read`, `skill_write` and `skill_admin`. `skill_admin` is the approval
gate, opt-in so that a client can propose but not approve its own drafts.
Grant them in either place:

- **CLI:** `vornikctl companion grant --project <p> --client claude-code
  --skill-all`, or `--skill-read`, `--skill-write` and `--skill-admin` one at
  a time. `--skill-write` implies `--skill-read`. `--skill-admin` and
  `--skill-all` need an administrator: a key listed in `admin.allowed_keys`.
- **Web UI (Enterprise):** **Manage → Keys & access** (`/ui/admin/keys`)
  toggles each key's memory and skill capabilities, with no new key needed.

Capabilities are read on every request, so a grant takes effect on the key's
next call.
