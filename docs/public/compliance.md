# Compliance status

**Last updated:** 26 December 2026

Where Vornik stands on the EU AI Act and GDPR, including what is not done.

| | Status |
|---|---|
| **EU AI Act Art 50(1)** (telling people they talk to an AI) | 🟢 Implemented on every conversational and publishing surface |
| **EU AI Act Art 50(2)** (machine-readable marking) | 🟢 Built: signed marks, a ledger and public detection; the duty has applied since 2 Dec 2026 |
| **EU AI Act Art 4** (AI literacy) | 🟢 Documentation published for operators |
| **EU AI Act high-risk (Annex III)** | ⚪ Not applicable today; obligations begin 2 Dec 2027 |
| **GDPR, technical measures** | 🟡 In place, except that per-person rights reach linked records, and records that only mention a person through the search's confirmed proposals, and erasure needs PostgreSQL (see the gaps) |
| **GDPR, documentation** | 🟢 Templates for the record of processing, DPA and DPIA, and a statement of Vornik's own measures; ask for them |

**We do not claim to be "GDPR compliant".** In a self-hosted deployment you
are the controller. Measures only you can provide (encryption at rest,
backups, access review) are yours.

## Self-hosting

- Your data lives in your database (PostgreSQL, or SQLite for small
  installs), on your infrastructure.
- Data leaves your network only to services you configure: model providers,
  chat platforms, mail servers, forges, MCP servers, object storage, log sinks,
  browser push services and the assistants you connect. With local models and no external
  services, no content leaves. By default Vornik still sends an anonymous
  count at installation and at each new project
  ([telemetry](reference/telemetry-and-privacy.md)), and a packaged install
  downloads its agent image. Both can be switched off.
- No Vornik-operated cloud holds the data of a self-hosted install, so there is no
  vendor-side copy to breach. If you give us access for support, the data
  processing agreement applies.

## EU AI Act

### Article 50(1): people are told they are talking to an AI

Telegram, Slack, email, GitHub and GitLab comments and the web chat disclose
that replies are AI-generated. Chat surfaces disclose once per conversation.
Email, GitHub and GitLab comments carry the notice on every message, because they are
forwarded and quoted out of their thread. Each disclosure is recorded with a
timestamp and a hash of the exact wording served. Details:
[AI transparency](ai-transparency.md).

### Article 50(2): AI-generated content is marked

- **Marks.** A signed mark (Ed25519 today; a verifier reads each key's algorithm from the key list) in every carrier that can hold one:
  response and email headers, a hidden GitHub or GitLab comment, Slack message
  metadata, document metadata.
- **Ledger.** Every mark is recorded, including where a channel can carry
  nothing (Telegram, agent files, voice).
- **Detection.** Anyone can look up a content hash, verify a mark and fetch
  the public keys.
- **No watermark.** Vornik meets the law directly and does not follow the
  voluntary Code of Practice, which also asks for an invisible watermark.
  Voice replies are off by default because audio carries no watermark; an
  operator who turns them on records that they accept this.

Vornik was on the market before 2 August 2026, so this duty has applied to it
since **2 December 2026**. The marks were built before that date. How
marking works, its limits and how to check content:
[AI transparency](ai-transparency.md#how-ai-generated-output-is-marked).

### High-risk obligations (Annex III)

Vornik is not placed on the market as a high-risk system. If you put it to
an Annex III use (recruitment, credit scoring, education, essential
services, critical infrastructure), you change its intended purpose, and the
AI Act treats you as the **provider** of that high-risk system (Article
25(1)(c)), with the provider's duties under Article 16, from
**2 December 2027**. Using it yourself also makes you its deployer, with the
Article 26 duties. We then owe you cooperation (Article 25(2)): technical
documentation, the known limitations and failure modes, and access for
testing. [Building a high-risk system on Vornik](high-risk-systems.md)
gives you, point by point, what Article 13(3) asks your instructions for use
to contain, including human oversight (Article 14) and logs (Article 12); a
technical documentation skeleton (Annex IV); how to report a serious incident
(Article 73); and where data governance (Article 10) sits. Tell us if you plan
such a deployment.

## GDPR

### In place (shipped code)

- **Erasure.** Project-scoped hard deletion across all tables, including the
  cached embeddings of the project's memory. Per-person erasure with a
  preview: records only about that person are deleted; shared memory records
  are redacted and re-embedded. In the tasks and missions the person
  started, their name and identifiers are masked; an active mission is
  deferred until you stop it. Chunk-level eviction leaves a tombstone, so a
  deletion can be evidenced. Each run of an erasure, rectification or
  restriction keeps its own report; a re-run adds to the stored report
  instead of replacing it, so a request's whole history stays evidenced.
  Per-person erasure and rectification need PostgreSQL; on SQLite they are
  refused by name.
- **Requests.** `vornikctl subject` records each request, its verification
  and its one-month deadline (Art 12(3)), on PostgreSQL and SQLite. The
  doctor warns nine days before a deadline. Each exported item names its
  origin (date, task, file or channel) and the date it was linked to the
  person; `vornikctl subject provenance` lists where a person's data came
  from, or which people came in through one file, for your Art 14 notices.
  Every `vornikctl subject` command, except the list of open requests, records
  who ran it in the admin audit.
  Every LLM call records who received its prompt, so each report also
  lists the providers that received calls built from the person's rows,
  the recipients you must tell of an erasure or correction (Art 19).
- **Retention.** A sweeper with per-table and per-project windows and
  evidence floors. **Off by default**: you
  turn it on and choose the windows, starting from a recommended profile.
  Once it is on, a class with no window of its own is pruned on its
  compiled default, which `vornikctl doctor` lists. The doctor warns while
  personal data is kept indefinitely. Since 2027.1.0 the sweeper keeps the
  records linked to a person whose data is restricted (Art 18) and says how many.
  Copies that no link ties to the person, for example in a task's prompts, still
  go at their age. While a restriction is in force,
  deleting a project with such records needs an explicit confirmation, which
  the audit log records. Whether the sweeper is on or off, the push
  addresses and bearer tokens an assistant registers are deleted 7 days
  after no push can use them, and the event notices assistants subscribe
  to are kept 7 days. A web chat is deleted 30 days after its last message or
  task update, unless a restriction covers it. None of the three has a
  setting. A note that a connected assistant saves to memory expires after 30 days, unless the call or its
  key sets another life (at most 3,650 days). Memory has a period for each kind;
  specs and decisions that agents store have none.
- **Breach handling.** A breach ledger (`vornikctl incident`): the 72-hour
  clock runs from awareness; the authority and data-subject thresholds are
  asked separately. PostgreSQL only; SQLite: not yet.
- **Purpose limitation.** Memory chunks carry a sensitivity and purpose
  policy, evaluated on every retrieval; with retention on, block decisions
  are kept for a year by default. Autonomy's proposals expire with the
  tool-audit window (`tool_audit_days`), and since 2027.1.0 the safety checks of
  tool calls do too. Both hold texts that can name a person, and both are listed in
  the record of processing.
- **Accountability.** Audit trails for tool calls, chat, retrieval and
  ingest.
- **Access control.** User accounts, per-project scoping, API keys; OIDC
  single sign-on with group permissions in the Enterprise Edition. What one API
  key or account used and spent is shown to administrators only, where sign-in is on; a project
  member sees the project's totals and their own rows.

### Gaps

| Gap | Consequence | Status |
|---|---|---|
| **Per-person rights are partial** | `vornikctl subject` handles access, portability, erasure, rectification (Art 16) and restriction (Art 18), but only over records linked to that person. Access, erasure and restriction also cover the messages they wrote in chats and in tasks, the stored conversations their chats belong to and the notes the assistant keeps about them; access and erasure also cover their reminders, the tasks they started and the missions they started or wrote to. Rectification corrects memory records and knowledge-graph entities. Restriction withholds memory records, knowledge-graph entities with their relations and, since 2026.12.2, chat transcripts, task messages and extracted documents linked to the person, from prompts, agents, the document tools and support bundles; a restricted session or profile is kept out of the assistant's dispatcher. The graph extractor can still match a new mention against a restricted name. A record that mentions someone but was never linked to them is reached only when the search proposes it and an operator confirms it | Rectification and restriction shipped 2026-10-12; limits in §8 of the DPA template |
| **Erasure in conversation transcripts** | In a multi-person conversation, the person's own messages are replaced by a dated removal note and their identifiers masked elsewhere. What remains in others' messages is kept only on a ground the operator assesses per request. A record a running task still uses is deferred, and the request is reported as not fully actioned | Shipped 2026-10-30; limits in §8 of the DPA template |
| **Retention off by default** | Personal data other than web chats is kept indefinitely until you enable the sweeper. Cached search queries, which often name a person, are reached by no erasure; only the `embedding_cache_days` window removes them | Recommended profile shipped; `vornikctl doctor` warns |
| **No period for missions, reminders, the admin audit, extracted text and the chats of Telegram, Slack, e-mail and GitHub** | No sweep removes them, with the sweeper on or off. A stored chat of these channels goes with the erasure of its person. A mission's data goes with its project; a reminder can be deleted on its own. The text taken from documents, pictures and recordings, with the frames taken from videos, outlives the file it came from; it goes with its project, with the erasure of a person it concerns alone, or with `vornikctl erase artifact` | Planned |
| **SQLite installs** | Per-person erasure, rectification and the breach ledger need PostgreSQL. On SQLite a request can be recorded, verified, refused and tracked, but not executed by the software | Erasure and rectification are PostgreSQL-only by design; the breach ledger on SQLite is planned |

If you are evaluating Vornik for personal data at scale, weigh the first row.

### Yours as controller, with our templates

| Duty | What we provide |
|---|---|
| **Record of processing (Art 30)** | Template with a worked example; ask for it |
| **DPIA (Art 35)**, where it is triggered | Template, and a statement of Vornik's own measures (Art 32); ask for them |
| **Data processing agreement (Art 28)**, needed only where we process personal data for you (for example, support access) | Template meeting Art 28(3); ask for it |

### Sub-processors

Conversation content goes to the model providers you configure, listed on the
[AI transparency](ai-transparency.md) page. With local models, no
conversation content goes to a model provider outside.

Approval notifications, once a paired device turns them on, go through that
browser's push service (Google, Mozilla, Apple or Microsoft). Each one is
encrypted to the device and says only that a request is waiting, never what
it asks. The push service sees the device's address and when a notification
was sent.

## Contact

Security issues: [security](security.md). Compliance and data protection:
**enterprise@vornik.io**.

<!-- summary-reviewed-through: 2027.1.0 -->
