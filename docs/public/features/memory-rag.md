---
sources:
    - path: internal/featuredoctor/feature_memoryrag.go
      sha256: 828b03f4dfd773b54703d28d8966c92594506e20cddc133bf62eb89d094e723b
    - path: internal/memoryfirewall/evaluator.go
      sha256: e86f66f23ad5cd34f55b0bee562d59514951c709f0f9709b6684e34bfead55ed
    - path: internal/memory/gates.go
      sha256: 034603784fb246654664874a78fe7f9307f9e9d584b0c4b487cc5e605f75fe84
---
# Memory & RAG

!!! note "Community Edition"

    Memory, RAG, and the **memory firewall** all ship in the open-source
    **Community Edition**. The firewall enforces policy on a Postgres-backed
    deployment (where its evaluation audit lives); a single-process SQLite
    deployment runs unfiltered. See [Editions](../editions.md).


vornik can consolidate and semantically recall project memory so agents
carry context forward across tasks, with caches that cut cost and latency.
A **policy-aware firewall** governs what may enter that memory and what may be
read back out.

## Who can recall what

**The project is the boundary.** Each project has its own memory. Everyone who can use a
project, a person in a chat or on the pages, a companion key that may read memory, an
agent working on a task, can recall what is in that project's memory, whoever put it there. That is what
lets a family share birthdays and phone numbers, or a team its decisions.

So do not expect privacy inside a project:

- A note you ask the assistant in a chat to remember is kept in the project of that
  chat, and others in the project can recall it. "Personal" says whose note it is, not who
  can read it.
- A repository scope sorts memory by repository. It does not protect it.
- The [memory firewall](#the-memory-firewall) can hold back single entries, by
  sensitivity or by an agent's role, when you set it to `enforce`. It does not tell one
  person of the project from another.

For something others must not recall, use a project that only you, or only your key, can
use. An administrator of the installation can see every project.

## Enabling recall and caches

```bash
vornikctl doctor feature enable memory-rag
```

This enables the `memory.*` gates — LLM consolidation, response cache, and
embedding cache — and restarts the daemon during an idle window.

### Prerequisites

Semantic (vector) search requires a **PostgreSQL backend with the
[pgvector](https://github.com/pgvector/pgvector) extension** — the
`pgvector/pgvector` image ships it and vornik enables it on first boot. On a
SQLite backend there is no vector index, so recall degrades to keyword
(full-text / substring) search only.

The doctor checks that the embedding model is actually reachable. When
`memory.embedding_endpoint` is set, it probes that endpoint directly (the
endpoint embeddings really use — typically a local Ollama / TEI server),
not the chat-provider model catalog. If no embedding endpoint is
configured, embeddings fall back to the agent/chat endpoint and the chat
catalog is checked instead.

### Choosing an embedding model

In this version Vornik stores 1024 numbers for each note, and a model must
return exactly that many. `bge-m3` does.

Some models return more. Setup accepts the Qwen3 (`qwen3-embedding`) and OpenAI
(`text-embedding-3`) ones and asks them for 1024 numbers instead; it saves this
as `memory.embedding_shorten: true`. **Search is then somewhat less exact than
the model could be.** In our own test with a Qwen3 model, over 40 questions, the
right document came first for 32 instead of 36, and was among the first five for
37 instead of 38. `bge-m3`, which needs no shortening, came first for 34. We did
not test the OpenAI models. So use a wide model because it is the one you have,
not to get better search. Setup refuses other models that do not return 1024.
Storing a wide model's numbers at full length is planned, not available yet;
shortening will stay a choice.

**After changing the model**, notes already stored keep the old model's numbers,
and searching them by meaning does not work well. Setup names the projects. When
Vornik has restarted, run this for each of them, on the machine Vornik runs on
(on a managed instance, ask your operator):

```bash
vornikctl memory reembed --project <id>
```

A paid provider charges for it, so Vornik does not start it by itself. The
command renews notes. The names of people and things in the knowledge graph keep
the old model's numbers.

**Notes that were never stored by meaning.** If an earlier model did not fit,
some notes may be parked: only word search finds them, setup does not name their
projects, and Vornik does not retry all of them. After the restart, list a
project's parked notes and send them again by their ids:

```bash
vornikctl memory dlq list --project <id>
vornikctl memory dlq replay <note id> <note id>
```

## The memory firewall

The firewall is a deterministic, in-process check on the recall path — no LLM,
no extra database round-trips. It runs independently of the `memory-rag` feature
above and is **on by default in advisory mode**, so you get an audit trail from
day one without changing behaviour.

### Per-chunk policy

Every memory chunk carries a policy with several dimensions, all of which must
be satisfied for a chunk to be served:

- **Sensitivity tier** — `public`, `internal` (default), `confidential`, or
  `restricted`. A `restricted` chunk is only served to a request that carries an
  operator identity, so anonymous, autonomy-driven recalls can't read it.
- **Expiry** — a chunk past its expiry is blocked.
- **Tenant** — a tenant-tagged chunk is only served to a matching tenant.
- **Permitted roles** — which roles may read the chunk.
- **Allowed purposes** — `operational` (default), `training_data`,
  `audit_review`, or `compliance_export`.

When a chunk is refused, the decision is one of a small set of reasons
(`block_expired`, `block_tenant_mismatch`, `block_role_not_permitted`,
`block_purpose_not_allowed`, `block_sensitivity_tier`) — recorded for audit and
usable as a filter when you review evaluations.

Chunks classified as credentials are forced to `restricted` even if pasted by an
operator, and chunks whose content was refuted by validation are made
unreadable — so a known-bad or sensitive chunk can't leak through a permissive
default.

### Enforcement modes

| Mode | Behaviour |
|------|-----------|
| `off` | evaluate and audit only; blocked chunks still surface |
| `advisory` *(default)* | blocked chunks still surface, each tagged with a policy warning |
| `enforce` | blocked chunks are dropped from results entirely; when the policies cannot be read, nothing is returned |

The mode is resolved per request: a project-level `firewall.mode` override wins,
then the `VORNIK_MEMORY_FIREWALL_MODE` daemon environment variable, then the
`advisory` default. An unrecognised value safely coerces to `advisory`. Run in
`advisory` first to see what *would* be blocked, then move to `enforce` once the
policy is right.

```bash
vornikctl memory firewall mode                       # show the active mode
vornikctl memory firewall set-policy <chunk_id> \
    --sensitivity confidential --permitted-roles reviewer,lead
```

## Keeping secrets out of memory

Two ingest-side gates protect memory at write time:

- **Deny patterns** — `memory.deny_patterns` is a list of literal substrings
  (matched verbatim, so there's no regular-expression risk). A matching deposit
  is routed to quarantine for operator review rather than admitted. The list is
  hot-reloadable — editing it takes effect without a daemon restart.
- **Secret scanning** — content is scanned for credentials on the way in, and
  for memory the scan **cannot be downgraded to a no-op**: a detected secret is
  redacted (e.g. `[REDACTED:openai_key]`), and a deposit that's mostly secret is
  rejected outright rather than stored as a husk. The escape hatch
  `VORNIK_ALLOW_UNSCANNED_MEMORY` exists for deliberate, audited exceptions.

## Damaged text is never stored

Text that is not valid UTF-8, or that contains control bytes other than tab,
newline, carriage return and form feed, is refused from memory on every
ingest path. This is what a damaged upload looks like, for example base64 that
was copied by hand or by a model and lost a character. A refused document
stores nothing: a deposit through the ingest pipeline lands in quarantine, an
uploaded document is skipped and logged, and a `document-ingest` run names it
under `refused_damaged` in its index step's result. Re-send the file encoded
by a tool.

`vornikctl doctor` reports `memory_text_damage`: how many stored chunks were
examined and how many of them hold damaged text, with the ids of any that are
still recallable so you can forget them. On a large memory the first check after
a start can say "no verdict yet": run the doctor again a minute later.

## Minimum length of a note

Memory also refuses content too short to carry a fact. A note you or an
agent deposit deliberately, through the companion `remember` tool or by
asking the assistant in chat to remember something, needs at least three
words and ten characters. "My dentist is Dr Novak." is kept; "Dr Novak" is
refused, and the caller is told nothing was saved. Content from documents
and agent output is held to a higher floor (64 characters and 10 words),
because a fragment that short is usually leftover from splitting a document.

## Audit and compliance export

Every recall decision — in every mode, including `off` — writes an audit row
recording the chunk, the requesting role and purpose, the decision, and a digest
of the policy that was in force. Recalled chunks also carry a policy proof so a
workflow that cites a chunk can show it was allowed to.

Review and export evaluations:

```bash
vornikctl memory firewall evaluations --project research-desk --since 2026-06-01
vornikctl memory firewall evaluations --project research-desk --csv > compliance.csv
```

The CSV export streams RFC 4180 output over a 30-day window by default — suitable
for a compliance hand-off.

Two admin UI surfaces complement the CLI (don't confuse them):

- `/ui/admin/memory/firewall` — the firewall's policy evaluations, plus
  per-chunk policy detail and editing.
- `/ui/admin/memory-audit` — the broader retrieval and ingest audit log.

## Configuration reference

| Key / variable | Meaning |
|----------------|---------|
| `memory.deny_patterns` | substring deny-list; matches go to quarantine (hot-reloadable) |
| `firewall.mode` *(per project)* | `off` / `advisory` / `enforce`, overrides the daemon default |
| `VORNIK_MEMORY_FIREWALL_MODE` | daemon-level enforcement mode |
| `VORNIK_ALLOW_UNSCANNED_MEMORY` | audited escape hatch for the secret-scan clamp |

## Retain personal knowledge until you approve deletion

Projects can enable `retention.memory_require_approval` for a default 365-day
window since the last returned recall hit. Unused finite-TTL chunks remain
searchable while a paired-phone deletion request is pending; rejected or
unanswered requests keep the data and may be asked again after 30 days.
Longer stored TTLs and indefinite chunks are preserved. See
[Storage and Retention](../guides/storage-and-retention.md#approval-before-deleting-unused-project-memory)
for project configuration, historical last-use fallback and deployment steps.
