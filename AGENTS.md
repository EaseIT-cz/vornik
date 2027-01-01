# AGENTS.md — Vornik for AI agents

**Asked to install, connect or update Vornik?** Follow
[`AGENTS-SETUP.md`](AGENTS-SETUP.md). The rest of this file is only for
changing the code:

| your user wants | read there |
|---|---|
| Vornik installed, with a first task | Trust & safety, then Runbook A |
| to connect to a Vornik that already runs | the end of Runbook A |
| you to use Vornik's memory and delegation | Runbook B |
| an existing install updated | Runbook D |

**Changing this codebase?** The rules below apply to every agent and human.
They are stated here, not linked, because linked rules were read and not
followed. Code comments cite them as "AGENTS.md §N" or "CLAUDE.md §N"
(`CLAUDE.md` imports this file). "Tenets" is `https://docs.vornik.io`, the
full text with the history.

```bash
make build             # daemon + CLI
make test              # unit + agent shell + script tests
make test-integration  # the Postgres lane (needs PostgreSQL with pgvector)
make lint              # golangci-lint + the design (LLD) contract checks + shellcheck
```

Start with `https://docs.vornik.io` and `https://docs.vornik.io`; user-facing
docs are in `docs/public/`.

## 1. Design before code

**Recall the subsystem's design before you read or edit its code, and again
when the subsystem changes: every time you touch it, not once per session.**
`https://docs.vornik.io` is the authoritative
record, but it freezes facts at write time: check in the code that a file, flag
or function it names still exists.

| the design | you |
|---|---|
| is silent on what you are about to do | add it |
| contradicts what shipped | correct it, dated, and mark the stale text inline |
| does not exist for this surface | write one, in the order below |

1. **As-built first.** Describe what the surface does today, from its code,
   configuration and observed behaviour, not from memory or intent. Say what
   you measured (run times, sizes, counts) and what you inferred.
2. **Review it until GREEN** (no blocking finding left). A wrong picture of the present spoils every
   proposal built on it.
3. **Then the change**, as a dated section of the same design: what moves,
   why, what it costs and gives up. Review until GREEN.
4. **Then TDD:** failing test, change, passing test, and the design amended
   with what shipped.

- Never mix the as-built record and the proposal in one unreviewed draft.
- Configuration is not exempt: workflows, Makefiles and scripts count.
- **Amend the design in the same change as the surface it covers.** Never
  write a second document about one surface: retrieval serves either one.
- Changes that look contained ("one line", "obviously right") are where this
  is skipped most and where the design most often disagrees.

*(The public Community repository has no `https://docs.vornik.io`; the rule
holds for whatever design record that fork keeps.)*

## 2. Verify at CI scope, not at "it compiles"

Before claiming anything works, run `go test ./...` (SQLite), `make lint` and
`make test`. **For a change under `internal/persistence` or that touches SQL,
also `make test-integration`** (`-tags=integration`, Postgres): the two drivers diverge on things
SQLite tests pass, such as JSONB bytes and `LIKE` patterns.

**Read the exit code directly, never through a pipe:** `go test ./... | tail`
reports the exit status of `tail`.

## 3. A bug fix without a failing test is a guess

Write the test that fails before the fix and passes after it, and name the
incident in a comment. A test that cannot tell the broken code from the fixed
code demonstrates nothing. Make a rare interleaving deterministic (a seam, a hook);
do not gate on a stochastic reproduction.

**The test sits at the level where the bug was FOUND, or higher**, because
every level below already passed. Levels, lowest first: `unit`; `integration`
(real DB, git or HTTP handler); `executor-e2e` (the real daemon loop);
`e2e-lane` (a real container); `production` (operator observation; no test
reaches it, so it is compared as `e2e-lane`). A `review` or audit find also names the level where a user would
observe it, and counts there.

A `fix:` commit message carries `Found at: <level>` and
`Regression test at: <level> <test>`, plus `Lower because: <reason>` when the
test sits lower. The commit-msg hook (`make install-hooks`) refuses it
otherwise. Tenets §4.7 to §4.9.

## 4. Say what is true

- Give every number its scope: say what it does NOT cover.
- A control must tell "examined and clean" from "never examined". Publish the
  denominator: how many things were examined, not only how many were found. A
  denylist reports clean about every shape not on it.
- Do not document behaviour nothing implements: it stops the next person
  looking.
- Report failures with their output. "Tests pass" after a partial run is false.

## 5. Before improvising, check what exists

Most surfaces here have been solved once. Search for the prior art before you
build a second one: of two implementations of a check, one is wrong, usually
the newer. Prefer the
shipped skills and `vornikctl` verbs over hand-rolled commands.

## 6. Work as a team lead, and finish what is in hand

- **Delegate first, never idle-wait.** Reviews, edge-case brainstorms,
  critiques, summaries and research go to Vornik (the companion workflows or
  your agent namespace's team) before you start your own part. Keep one in
  flight, read results between steps, and verify what comes back.
- **Teams, not individuals.** A project is a domain, a workflow a capability,
  the swarm a team of roles with distinct jobs, tools and models.
- **Park side tasks.** File an off-goal bug or task, with evidence, as a GitHub
  issue (or with the backlog_deposit tool, which is swept into issues), or hand
  it to a parallel agent or Vornik task. Only production breakage or a blocker
  interrupts the goal. Keep an ordered in-flight list.
- **Write every operator idea down at once**, in an issue, the backlog tool or
  the design, so a compaction cannot lose it.
- **Assign the issue you work on** before you start, to the account you work
  under (an agent working for the operator assigns the operator). Never pick up or fold in one assigned to someone else: comment or ask.
  Unassigned issues and your own are open to you; an `operator-only` issue is
  the operator's. Tenets §9.7.
- **Clock the issue** with `tools/kit/scripts/issue-clock.sh`: `start N`,
  `switch N` when you move, `stop` when idle, `agent ID N` for each subagent
  you start (a subagent never runs the clock itself). At close,
  `tools/kit/scripts/issue-datapoints.sh N --post` writes the numbers into the
  issue body. `tools/kit` is a submodule of the Enterprise repository only (on
  a fresh clone: `git submodule update --init tools/kit`). Tenets §12.
- **Every issue opens with what the customer gets:** `**For the customer:**
  <one plain sentence>`, the outcome, with no code names, paths or jargon. Add
  it to an issue you touch that lacks it. Tenets §9.8.

## 7. Commit discipline

- `make lint` before every commit.
- Stage the exact paths you changed, never `git add -A` or `git add .`: others
  work in this tree at the same time.
- Commit locally; do not push unless asked.
- The message explains WHY and states what was verified.

## 8. Security-relevant code

If a change touches any of these, state the security impact in the commit
message, cover the invariant you relied on with a test, and re-review
`docs/public/security-model.md` (`make lint` asks for it):

- **Authentication, admin class, project scoping:** `internal/api/middleware.go`,
  `internal/api/admin_class_auth.go` (`OperatorSurfaceAccessFor`,
  `ErrorTextAccessFor`), `internal/api/routes.go`, `internal/httpx/realip/`
- **Process starts:** `internal/spawn/` (the only daemon-linked package that may
  start a process), `internal/architecture/spawn_law_test.go`
- **Sandbox one-shots:** `internal/sandboxtool/` (hardening flags, limits,
  `ffmpeg_guard.go`)
- **Agent containers and workspaces:** `internal/runtime/manager.go`,
  `internal/runtime/pool.go`, `internal/executor/artifacts.go`,
  `internal/safepath/`
- **Secrets and redaction:** `internal/secrets/secrets.go`,
  `internal/egressscan/`, `internal/report/scrubbed_view.go` (`ScrubLines`),
  `internal/chatview/`
- **Untrusted content:** `internal/outputguard/`, `internal/untrusted/`,
  `internal/taintlineage/`, `internal/memory/gates.go`, `internal/memoryfirewall/`
- **Outbound:** `internal/netguard/`, `internal/mcp/client.go`,
  `internal/mcp/mutating_tools.go`, `internal/config/stdio_mcp_guard.go`
- **Approvals:** `internal/approval/` (`CanonicalSHA256`),
  `internal/approverdevice/`, `internal/brokeractions/worker.go`,
  `internal/agentadmin/`
- **Data protection:** `internal/datasubject/`, `internal/aidisclosure/`,
  `internal/retention/`

Every such change keeps these rules:

- A new outbound HTTP client has an explicit timeout, reads through a size cap,
  and dials through `netguard` unless it is loopback by construction.
- A new process start goes through `internal/spawn`; the import law refuses
  anything else.
- A new podman invocation goes through `internal/sandboxtool` (one-shot) or the
  runtime manager (agent), never a hand-built argv.
- A new place that stores or forwards model or tool text passes a secrets
  checkpoint.
- `go test -race -short ./...` and `make vulncheck` (`govulncheck`, a required
  CI job) stay green.

## 9. Keep it simple

Code reads top to bottom without a map.

- **Abstract to remove repetition, not in anticipation of it.** At the second or
  third copy, extract one plain helper. No framework, interface or option set
  for a caller that does not exist yet.
- **Choose the obvious construct:** a function over a type hierarchy, a loop
  over a generic pipeline, an explicit branch over a clever table, unless the
  simpler form is clearly worse.
- **Overengineering and duplication are both defects.** A review names either.

## 10. Write for the reader

Write fact-focused narratives (the Amazon style): lead with the answer, give
numbers with source and scope instead of adjectives, say each thing once, cut
what does not change the reader's understanding or action. Short sentences,
plain words, active voice.

**A document you touch is rewritten to this style in the same change,
re-reviewed and re-ingested:** all of it when it is a public page or under
about 300 lines; otherwise the sections you touched, plus an issue (label
`docs-style`) for the rest. The review checks that no fact was lost. Tenets §11.

<!-- summary-reviewed-through: 2027.1.0 -->
