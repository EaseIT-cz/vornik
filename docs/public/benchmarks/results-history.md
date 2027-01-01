# Results history

Earlier results, kept as they were published: rows are never edited after a
release ships, so they move here unchanged when the [results page](results.md)
keeps only what is current (2026-12-05). A regression still shows as a worse
next row on the results page.

## LongMemEval — retrieval, all six abilities (tier 2, cold corpus)

The open memory axis: 120 items, 20 from each of LongMemEval's six abilities,
scored without a judge (context recall, context precision and MRR against
the dataset's gold documents). The store is cleared before every run.

| Release | Items | Abilities | Context recall | Context precision | MRR | Runs | Key |
|---|---|---|---|---|---|---|---|
| `2026.8.8-40-g2698eb67` | 120 | all 6 | 0.9900 ±0.0036 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `93a6e7a0729b` |
| `2026.8.9-50-g4b343821` | 120 | all 6 | 0.9891 ±0.0036 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `93a6e7a0729b` |
| `2026.9.4-205-g97fb8b36e` | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `28fd464fb163` |
| `2026.9.4-207-g61634a063` | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `ed7ea84021e0` |
| `2026.9.6-117-gee40525c8` (2026.9.7) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `4a95cccf5f7a` |
| `2026.9.8-52-g86d3af802` (2026.10.1) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `0c4971cc78ae` |
| `2026.10.1-55-gc800c23be` (2026.10.2) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `dcfeaf709dc5` |
| `2026.10.1-77-gbb5238eb2` (2026.10.3) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `16a79559dd84` |
| `2026.10.4-171-g2213d297b` (2026.10.5) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `d2ffc5b3e11e` |
| `2026.10.5-535-g3a228c188` (2026.10.6) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `496e1e5efb22` |
| `2026.10.6-439-g67cafb8e9` (2026.10.7) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `9d32bf3c9a33` |
| `2026.10.7-130-ge8dc9aab6` (2026.11.1) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `be04eee379bd` |
| `2026.11.1-76-g8e62945d8` (2026.11.2) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `4888e3c70ece` |
| `2026.11.2-60-ge0920131c` (2026.11.3) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `83861e2a27ad` |
| `2026.11.4-93-g39bb57729` (2026.11.5) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `cc29288955b4` |
| `2026.11.5-43-g9ddc2346b` (2026.11.6) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `b2f357f24226` |
| `2026.11.6-69-ge071d5996` (2026.11.7) | 120 | all 6 | 0.9851 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `b52c1aa13579` |
| `2026.12.7-1394-g842a42178` (2027.1.0) | 120 | all 6 | 0.9803 ±0.0000 | 0.9854 ±0.0000 | 0.9958 ±0.0000 | n=3 | `d679697151af` |

Figures from `bench memory aggregate` over three run directories; standard
deviations are sample (n−1).

**What each row adds.** Rows 5 to 17 are each identical to the one
before to four decimal places across three deterministic runs. Its key is new
only because `daemon_revision` moved (plus `harness_revision` for 2026.10.7
and 2026.11.1).
The dataset revision, `max_tokens`, item selection and embedder
(`openai/qwen3-embedding:0.6b@1024d`) are unchanged, and each run cleared a
store of 1,897 chunks.

| Row | Why it was measured | What it does NOT show |
|---|---|---|
| 1. `2026.8.8-40` | First run on the cold axis | Shares row 2's key, so row 2's limits apply |
| 2. `2026.8.9-50` | First release-over-release comparison: recall −0.0009 against sd 0.0036 and a 3σ threshold of ±0.0107, so no regression; sd reproduced exactly | Key PARTIAL. Reranker on (path `context-assembly+rerank`), so not deterministic by construction: right for reporting the system as shipped, wrong for a CI gate, which needs the reranker off. n=3 cannot resolve a sub-point move |
| 3. `2026.9.4-205` | First complete key (`observed_embedder` and `daemon_revision` were empty on every earlier run), so it starts a new comparable set. Recall 0.9851, −0.0040, a third of the 3σ threshold | Not a clean comparison: the extraction model was down, so the corpus was built by the embedder alone; that also explains sd 0.0000. Run with `--accept-unverified-path`, reranker off |
| 4. `2026.9.4-207` | The binary installed in production; identical metrics, new key because the build moved from `-205-…-dirty` | — |
| 5. 2026.9.7 | The retrieval path changed twice (2026.9.5 recency ranking and series supersession; 2026.9.7 document supersession, versions stored whole under artifact-salted chunk hashes) | Each item is ingested once into a cold store, so re-ingest supersession is never exercised; covered by the daemon's tests and verified live |
| 6. 2026.10.1 | The minimum deposit size from a companion client was lowered, on this benchmark's ingest path; the corpus stayed 1,897 chunks, so it admitted nothing new here | Not a test of the size floor itself |
| 7. 2026.10.2 | No-regression check (agent administration, update path, packaging) | — |
| 8. 2026.10.3 | No-regression check (macOS release check, Hermes catalog readiness, EULA 3) | — |
| 9. 2026.10.5 | Companion note ingest changed (a forgotten memory added again is reinstated; a refute takes the strictest route) and recall records each result's use | Never forgets or refutes, so those paths are covered by the daemon's tests only |
| 10. 2026.10.6 | Article 18 restriction became default-deny on every chunk read, and companion tools refuse undeclared arguments. A first attempt at `aa2dc8d5d` was refused at the leakage probe because the harness sent an undeclared `max_tokens`; the harness no longer sends it. Run 1 cleared 4 chunks (the failed attempt's leftovers) | One unrestricted project, so the restriction is exercised only on its pass-through side |
| 11. 2026.10.7 | Every recall path honours the repository scope; each hit carries a provenance label. Each item is deposited and recalled under its own scope with `strict_scope` | Deposits use class `research`, so the trust changes for `decision` and `spec` deposits and delegated ingests are covered by the daemon's tests only |
| 12. 2026.11.1 | The recall path changed (the architect answers only from the checked design record) and the embedding client now dials through the SSRF guard. Measured 2026-11-01 on `e8dc9aab6`; the commits after it are documentation only | The design-record filter applies to architect answers, which this benchmark does not ask for; covered by the daemon's tests |
| 13. 2026.11.2 | The search SQL gained a sensitivity cap, and an agent's search now records its task in the retrieval audit. Measured 2026-11-06 on `8e62945d8`; the commits after it are documentation and a test only | No role in this benchmark sets a cap, so the cap's filtering is covered by the daemon's tests (every search statement, on PostgreSQL) only |
| 14. 2026.11.3 | Recall queries are scanned for secrets before the retrieval audit stores them; the memory secret checkpoint catches short unlabelled tokens; failed embeddings back off longer and a dead-lettered chunk is retried; provenance labels say when a version was pushed and replaced, or redacted. Measured 2026-11-09 on `e0920131c`; the commits after it are a Hermes plugin fix and documentation | The benchmark's items carry no secret-shaped text and no embedding fails, so the scan, the backoff and the dead-letter retry are covered by the daemon's tests only |
| 15. 2026.11.5 | No retrieval, ingest, embedding or scoring path changed. The one memory change is an operator verb that retires a document whose file is gone (`vornikctl memory supersede-missing-documents`), which the benchmark never calls. Measured 2026-11-14 on `39bb57729`; the commits after it are a settings-form check, the dispatcher's report-back wording and release documents | The verb's retirement is covered by the daemon's tests only |
| 16. 2026.11.6 | The verification path changed: a chunk verified only on its own producer's stamp is demoted. Measured 2026-11-16 on `9ddc2346b`; the commits after it are release documents | The benchmark deposits as one client and never re-verifies a chunk, so the demotion itself is covered by the daemon's tests only |
| 17. 2026.11.7 | The embedding paths changed: a knowledge-graph entity stored without a vector during an embedder outage is re-embedded, a provider outage never quarantines a knowledge-graph chunk, and a managed instance's owner can enable memory with their own key. Measured 2026-11-19 on `e071d5996`; the commits after it are release documents, a settings-form entry, a test and the quickstart's HTTPS front door | The benchmark builds no knowledge graph (0 entities cleared) and its embedder never fails, so the re-embed and the quarantine rule are covered by the daemon's tests only |
| 18. 2027.1.0 | Recall is 0.0048 lower than in row 17; precision and MRR are the same. Two more of the 20 `multi-session` questions miss one document each (0.9442 to 0.9150). **The cause is not a change in Vornik's code:** the 2026.11.7 code, run once more on the same machine against today's embedding server, misses the same documents and also gives 0.9150. The likely cause is the embedding server (Ollama 0.40.26 on 2026-12-28): its numbers for the same text differ slightly from those stored in August (17 of 17 texts). The older server was not run again. Measured 2026-12-28 on `842a42178`; no memory code changed after it | The key does not record the embedding server's version, so rows 17 and 18 differ in something the key does not show. The new setting `memory.search_candidates_per_arm` was tested on its own ([results](results.md#longmemeval-retrieval-all-six-abilities-tier-2-cold-corpus)); the reranker was off in this row |

Rows 2 to 13 carry `retrieval_path_unverified`: the harness trusts the
daemon's reported recall method rather than observing it.

**Per ability** (row 2's three runs):

| Ability | Context recall | Context precision | MRR | Items |
|---|---|---|---|---|
| `knowledge-update` | 1.0000 ±0.0000 | 1.0000 ±0.0000 | 1.0000 ±0.0000 | 20 |
| `multi-session` | 0.9564 ±0.0250 | 0.9667 ±0.0000 | 0.9750 ±0.0000 | 20 |
| `single-session-assistant` | 1.0000 ±0.0000 | 1.0000 ±0.0000 | 1.0000 ±0.0000 | 20 |
| `single-session-preference` | 1.0000 ±0.0000 | 1.0000 ±0.0000 | 1.0000 ±0.0000 | 20 |
| `single-session-user` | 1.0000 ±0.0000 | 1.0000 ±0.0000 | 1.0000 ±0.0000 | 20 |
| `temporal-reasoning` | 0.9833 ±0.0144 | 0.9458 ±0.0000 | 1.0000 ±0.0000 | 20 |

**Where it loses.** `multi-session` is the only ability that misses recall,
and its recall varies between runs (sd 0.0250): evidence spread across
sessions is the weakest case, and which items miss changes from run to run.
`temporal-reasoning` has the lowest precision (0.9458): it finds the right
documents and adds extra ones.

**Dataset:** LongMemEval v1-cleaned (`xiaowu0162/longmemeval-cleaned`,
September 2025), `longmemeval_oracle.json`, `sha256
821a2034d219ab45846873dd14c14f12cfe7776e73527a483f9dac095d38620c`.
**Budget:** `max_tokens=4096`. **Judge:** none.

## Agent quality — 2026.9.0 (first scored arm)

30 software tasks through a multi-agent `dev-pipeline` swarm, scored against an
operator-reviewed answer key. It measures the control logic's decisions (what
the lead granted, whether roles followed their output schemas, whether agents
called tools correctly), not retrieval.

| Release | Tasks | Task success | Schema conformance | Tool-call validity | Steps with no output | Cost/task |
|---|---|---|---|---|---|---|
| `2026.8.9-70-g5d247f72` (shipped as **2026.9.0**) | 30 | 100.0% | 0.985 | 1.000 | 9.7% | $0.29 |

Same arm: 667,801 tokens and 62.4 tool calls per task, 0 escalations, 0 schema
retries, $8.79 in total.

**Read the step figure with the success figure.** Task success is 100%, but
14 of 144 terminal steps (9.7%) produced no output: 8 hit the iteration cap,
4 entered a degenerate tool loop, 2 failed. Recovery absorbed them.

**The model is part of the result.** `Qwen/Qwen3.8-27B-FP8`, self-hosted on
one machine. Over about 244,000 tool calls on two deployments, it entered
identical-repeat tool loops 26 times as often as a mix of larger hosted models
(0.52% of calls against 0.02%), and changed approach after a nudge 36% of the
time against 82%. A self-hosted 27B is what someone running Vornik at home
has, so this row describes the harder case; a large hosted model behind the
same control logic sees the lower rate. The comparability key pins the
model, so an arm on another model cannot silently replace this row.

**Cost corrected on 2026-09-19.** First published as $0.74 per task and
$25.23 in total: the model was missing from the pricing table, so calls were
billed at the default $1.00/$3.00 per million tokens instead of $0.35/$2.75.
The corrected figures come from the arm's recorded tokens (22,353,287 prompt,
351,933 completion). They are an upper bound: this path did not report
prompt-cache reads, and a later pass on the same model served 79.5% of prompt
tokens from cache at a tenth of the input rate. Quality figures are
unaffected.

**What this row does NOT establish.**

- **No pass or fail.** `bench agent gate` refused a verdict: resolving a
  5-point effect at the inherited σ of 0.0604 needs 12 paired tasks; this arm
  has 5, which resolve 7.6 points.
- **No trend.** It is the first scored arm.
- **No noise floor for this task set.** The σ comes from an earlier 3-task
  measurement of a different set.
- **Partly reproducible.** The task sets and answer keys
  were published on 2026-11-15. This row's record does not name its set's
  version, so a re-run uses the closest published set, not this exact one.

**Provenance.** The daemon binary and agent image are recorded by content
digest in the arm key, and batches that disagree on any axis are not merged.
Arms recorded before 2026-08-29 carry no agent-image identity (the executor
discarded it), so they cannot serve as a baseline. This is the first arm with
real image provenance.

## LongMemEval — the six-item warm axis (closed)

**Closed on 2026-08-21.** Until `98037e34` the harness did not clear the store
its flag (`--i-know-this-wipes`) promised to clear, so runs repeated against
an already-ingested, warm corpus. Every run since is cold. The missing clear
moved scores: on three runs of the same 120 items, admitted deposits went
426 → 426 → 209 as the store filled, and judged accuracy moved from 0.692 to
0.750 after a manual wipe. Warm figures understate the system by an amount
nobody has bounded, because a deduplicated item loses the haystack it is
scored against.

| Release | Items | Ability | Context recall | Context precision | MRR | Runs | Key |
|---|---|---|---|---|---|---|---|
| `2026.8.3-13-g13476b8f` (baseline, pre-tracking) | 6 | temporal-reasoning | 1.0000 ±0.0000 | 0.9444 ±0.0000 | 1.0000 ±0.0000 | n=3 | `d0fa4f0f8389` |
| `2026.8.7-48-g0e450f9c` (shipped as **2026.8.8**) | 6 | temporal-reasoning | 1.0000 ±0.0000 | 0.9444 ±0.0000 | 1.0000 ±0.0000 | n=3 | `e865104e9959` |

The same six items measured cold on 2026-08-27, reranker off:

| Release | Items | Ability | Context recall | Context precision | MRR | Runs | Key |
|---|---|---|---|---|---|---|---|
| `2026.8.9-50-g4b343821` | 6 | temporal-reasoning | 1.0000 ±0.0000 | 0.9444 ±0.0000 | 1.0000 ±0.0000 | n=3 | `e865104e9959` |

- **Warm and cold are identical on these six items** once the reranker is
  off, all with sd 0.0000.
- **A cold figure of MRR 0.9444 ±0.0481** (in the [hindsight comparison](results.md#comparison-hindsight-090-same-items-same-budget)) was
  first attributed to an LLM titler making ingest non-deterministic. That was
  wrong: the reranker reorders results between runs. With it off, the path is
  deterministic warm and cold.
- **The 2026.8.8 row** was taken at `0e450f9c`, four commits before the tag;
  those commits touch only release notes and installer plumbing. Its key is
  PARTIAL (extraction, answer and judge models left empty), so the two warm
  rows are "not provably comparable"; every field that sets what was measured
  matches.
- **The key could not tell warm from cold until 2026-09-03**: the warm 2026.8.8
  row and the cold row share key `e865104e9959`. The key now carries an
  observed `corpus_regime` and `daemon_revision` (harness version 4 → 5).
  These rows keep their version-4 keys as history.

Item ids scored: `gpt4_2655b836`, `gpt4_2487a7cb`, `gpt4_76048e76`,
`gpt4_2312f94c`, `0bb5a684`, `08f4fc43` (the first six `temporal-reasoning`
items in file order). The rows were produced with:

```bash
curl -sLO https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/main/longmemeval_oracle.json
scripts/bench-reproduce.sh --dataset-path ./longmemeval_oracle.json \
    --category temporal-reasoning --items 6 --runs 3 --database <your-bench-db>
```

Today this command produces a cold result: with the reranker off it
reproduces the figures above exactly (measured 2026-08-27, sd 0.0000 on all
three metrics); with it on, MRR varies between runs.

## Releases with no row, and why

The policy in `RELEASE.md` requires a row per release from `2026.8.4`. It was not
followed. Rather than leave the gaps silent — which reads as "nothing regressed" —
each is stated:

| Release | Row | Why |
|---|---|---|
| `2026.8.4` | none | No benchmark run was taken. Not backfillable: it would need the tagged binary rebuilt *and* the bench deployment's models restored to what they were, and those were changed during 2026.8.7. |
| `2026.8.5` | none | As above. |
| `2026.8.6` | none | As above. |
| `2026.8.7` | none | No run. The reason was recorded at the time in the 2026.8.7 release notes: every outward-facing provider was disabled and all roles moved to a locally served model during that cycle, so a run could not be pinned to the baseline row's axes. |
| `2026.8.8` | **yes** | Both axes above. The warm row was measured at `0e450f9c`; the cold row at `2698eb67`. |
| `2026.8.9` | none *at the tag* | No run was taken at `2026.8.9` itself. The tree past it is measured on both memory axes above. |
| `2026.9.0` | **agent row only** | The agent arm above was taken on the release candidate (`2026.8.9-70-g5d247f72`). No LongMemEval row: the memory axes were measured 50 commits earlier in the same cycle and nothing in the intervening work touches the retrieval path. Stated rather than left as a silent gap. |
| `2026.9.1` | none | No run was taken. The cycle is bug fixes and the forge re-review feature; nothing in it touches ingestion, embedding, retrieval or the agent harness, so the axes stand where `2026.8.9-50-g4b343821` (memory, both axes) and `2026.8.9-70-g5d247f72` (agent arm) left them. A row measured on an unchanged path would add a data point without adding evidence, and the cost of a 120-item n=3 run is not free. Stated rather than left as a silent gap. |
| `2026.9.2` | none | No run was taken. The cycle moves the agent loop's eleven filesystem/git tools from bash into a Go helper with behaviour pinned by a 64-case golden, and adds persistence and replay instruments; it does not touch ingestion, embedding, retrieval or the harness's scoring path, so the axes stand where the rows above left them. The agent arm *should* be re-measured on the Go helper before the next loop slice moves more of it — that is filed as work, not claimed here. Stated rather than left as a silent gap. |
| `2026.9.3` | none | No run was taken. The cycle is the update path and the pulled agent image; it does not touch ingestion, embedding, retrieval or the harness. Stated late — this row was added with 2026.9.4's — rather than left as a silent gap. |
| `2026.9.4` | none | No run could be taken: the benchmark arm's model endpoint has been unreachable since 2026-09-04 (it now accepts and immediately resets, which a port check reads as up). The cycle does not touch ingestion, embedding, retrieval or the scoring path; it does change what a multi-system-step workflow's agent receives, which is not measured here. Stated rather than left as a silent gap. |
| `2026.9.5` | none — **a gap, not a waiver** | No run was taken, and this cycle DID change the retrieval path: recall began ranking by recency and letting a recurring series supersede its earlier members. It shipped unmeasured on the axes above. Stated late — this row was added with 2026.9.7's, whose run measures the tree that includes it — rather than left as a silent gap. |
| `2026.9.6` | none | No run was taken. The cycle bounds agent containers and fixes the adoption board; the board reads the retrieval and ingest audit ledgers but changes neither path. Stated late, with 2026.9.7's, rather than left as a silent gap. |
| `2026.9.7` | **yes** | The memory open axis above, on the release build (`2026.9.6-117-gee40525c8`, n=3). The cycle changes ingestion and retrieval, so a waiver was not open to it. The v9 agent-harness arms run on the slow-hardware track and are reported in the release notes, not in this table. |
| `2026.9.8` | none | No run was taken. The patch changes only the companion endpoint's reply to a `GET` stream request, plus test fixtures. It touches no ingestion, embedding, retrieval or scoring path, so the axes stand where 2026.9.7's measured row left them. Stated rather than left as a silent gap. |
| `2026.10.1` | **memory row only** | The memory open axis above, on the release build (n=3). The cycle lowers the minimum size of a deliberate memory deposit from a companion client, and this benchmark ingests through that path, so a waiver was not open to it. **No agent row.** The cycle changes the agent harness substantially (the router step, the retry ladder, the prompt-token budget and the tool-result cap), so this is a gap, not a waiver. The agent arm's model is the self-hosted Qwen3.8-27B on the endpoint that has been unreachable since 2026-09-04, and the comparability key pins the model, so a run on any other model would start a new table that cannot show a regression against the 2026.9.0 row. A substitute arm on a locally served 20B model was considered and not run: one arm is about 20M prompt tokens, which on the reference host's integrated GPU is days, not hours. The changes are covered instead by regression tests that replay each incident, and by an end-to-end lane that drives a front-end agent through the broker on a locally served model. |
| `2026.10.2` | **memory row only** | The memory open axis above, on the release candidate (`2026.10.1-55-gc800c23be`, n=3), identical to 2026.10.1. The cycle did not touch ingestion, embedding, retrieval or scoring (agent administration, approver devices, sealed agent credentials and release packaging), so the row is the no-regression check. Stated late, with 2026.10.5's, rather than left as a silent gap. |
| `2026.10.3` | **memory row only** | The memory open axis above, on the release candidate (`2026.10.1-77-gbb5238eb2`, n=3), identical to 2026.10.2. The cycle touched no ingestion, embedding, retrieval or scoring path (the macOS release check, the Hermes plugin's catalog readiness, EULA version 3). Stated late, with 2026.10.5's, rather than left as a silent gap. |
| `2026.10.4` | none | No run was taken. The cycle changes no daemon-side ingestion, embedding, retrieval or scoring code: its memory changes are the Hermes plugin's forgetting (0.8.0), which calls the existing correction path from the client, plus tests (one measures a companion note as one chunk); the rest is broker grants, agent administration and approval transport. The axes stand where 2026.10.3's row left them, and 2026.10.5's row measures the tree that includes this cycle. Stated late, with 2026.10.5's, rather than left as a silent gap. |
| `2026.10.5` | **memory row only** | The memory open axis above, on the release candidate (`2026.10.4-171-g2213d297b`, n=3), identical to 2026.10.3. The cycle changes the companion note ingest path (memory reinstate after a forget, the refute route) and makes recall record each returned result's use, so a waiver was not open to it. No agent row, for the reason stated under 2026.10.1: the arm's model endpoint is still unreachable. |
| `2026.10.6` | **memory row only** | The memory open axis above, on the release candidate (`2026.10.5-535-g3a228c188`, n=3), identical to 2026.10.5. The cycle makes the Article 18 restriction default-deny on every chunk read and makes recall refuse undeclared arguments, so a waiver was not open to it. This entry records the memory row only; no agent row is published for this release in this table. |
| `2026.10.7` | **memory row only** | The memory open axis above, on the release candidate (`2026.10.6-439-g67cafb8e9`, n=3), identical to 2026.10.6. The cycle changes the recall paths (repository scope on every path, a provenance label on every hit), so a waiver was not open to it. This entry records the memory row only; no agent row is published for this release in this table. |
| `2026.11.1` | **yes, both** | The memory open axis above, measured on `2026.10.7-130-ge8dc9aab6` (n=3), identical to 2026.10.7; the cycle changed the recall path, so a waiver was not open to it. The agent axis: the open-weight arms in [Agent quality](results.md#agent-quality-a-4b-active-open-weight-model-on-one-gpu-2026-10-31), measured on `2026.10.7-94-g3246baad0`, part of this release; they start a new table (different model and hardware from 2026.9.0). |
| `2026.11.2` | **memory row only** | The memory open axis above, measured on `2026.11.1-76-g8e62945d8` (n=3), identical to 2026.11.1; the cycle changed the search SQL (the sensitivity cap) and the retrieval audit, so a waiver was not open to it. **No agent row, and this is a gap, not a waiver.** The cycle adds the `writing-style` guidance block to every agent prompt, which the agent axis would measure; the arm was not re-run for this release. The agent axis therefore stands at 2026.11.1's row, which does not include the block. |
| `2026.11.3` | **memory row only** | The memory open axis above, measured on `2026.11.2-60-ge0920131c` (n=3), identical to 2026.11.2; the cycle changed the memory checkpoint, the recall audit, the embed retry and the provenance labels, so a waiver was not open to it. **No agent row.** An agent arm did run on this release's code (`gemma-4-26b-a4b`, 30 tasks × 3, harness 11 at `35fb8e0b0`), but it was pre-registered as the end-to-end check of the benchmark fix that stopped checkpoint exits counting as successes and workspace state leaking between tasks, not as a scored arm, so its numbers are not published as a row. Harness 11 counts a run that stops at a checkpoint as not finished, which the harness behind the 2026-10-31 rows counted as finished; the next scored arm starts a new table for that reason. On that check: 70 of 90 runs finished, 19 stopped at a checkpoint, 1 failed, and no task read an earlier task's work from git. |
| `2026.11.4` | none | No run was taken. Its release notes say so: no retrieval, memory or agent-prompt code changed since 2026.11.3 (the memory, chat and benchmark code differed in comments only). Stated late, with 2026.11.5's, rather than left as a silent gap. |
| `2026.11.5` | **memory row only** | The memory open axis above, measured on `2026.11.4-93-g39bb57729` (n=3), identical to 2026.11.3. The cycle's memory change (a verb that retires documents whose file is gone) is off the benchmark's path, so the row is the no-regression check. **No agent row.** The cycle adds no agent-prompt guidance the agent axis measures; the dispatcher prompt changed (no follow-up promise on a channel that cannot deliver one), and the dispatcher is not on the agent axis. |
| `2026.11.6` | **memory row only** | The memory open axis above, measured on `2026.11.5-43-g9ddc2346b` (n=3), identical to 2026.11.5; the cycle changed the verification path, so a waiver was not open to it. **No agent row.** The cycle adds no agent-prompt guidance the agent axis measures. Stated late, with 2026.11.7's, rather than left as a silent gap. |
| `2026.11.7` | **memory row only** | The memory open axis above, measured on `2026.11.6-69-ge071d5996` (n=3), identical to 2026.11.6; the cycle changed the embedding paths, so a waiver was not open to it. **No agent row.** An agent calibration arm (polyglot) was running at release on this cycle's code; it was pre-registered as calibration, not as a scored arm, so it is not a row. The release was cut early for the AWS DevOps Agent listing. |
| `2026.11.8` | none — **a gap, not a waiver** | No run was taken and no row was written at release; found on 2026-11-28 while preparing 2026.12.0, and stated late, as 2026.9.6's was. The cycle changed the check that decides whether a recalled link is still live, the recall audit ledger, and how the skill distiller judges a memory search step. It did not change ranking or embedding. |
| `2026.12.0` | none | No run was taken. The cycle's memory change is how the memory workers signal that they stopped (once, on every return), which touches no ingestion, embedding, retrieval or scoring path. The agent learning study (four arms, pre-registered) is running at release; its result goes into a later 2026.12 release and is not a row here. |
| `2026.12.1` | none | No run was taken. The cycle's memory changes record which endpoint received each embedding call (a label on the usage record, GDPR recipients) and read a file's owner portably for the Windows build; neither touches ingestion, embedding output, retrieval or scoring, and no agent prompt changed. The agent learning study's v3 task set is calibrating at release; its arms run on a later build. |
| `2026.12.2` | none | No run was taken. The cycle's memory-adjacent changes widen what a data-subject restriction withholds and what the subject search reads (chat turns, task messages, extracted documents); neither touches ingestion, embedding, retrieval ranking or scoring, and no agent prompt changed. The gemma4 learning study is published as measured; the qwen4 study's arms are running at release. |
| `2026.12.3` | none | No run was taken, and no row was written at release; stated late, with 2027.1.0's, as are the four below. The memory code changed only in comments and by the removal of unused code. |
| `2026.12.4` | none | No run was taken. The memory code did not change. A companion key can carry a default expiry for its notes, which this benchmark does not set. |
| `2026.12.5` | none | No run was taken. A stored chunk records which key wrote it, and a search can filter on that. Ranking, embedding and scoring did not change. |
| `2026.12.6` | none | No run was taken. The memory code did not change. |
| `2026.12.7` | none: **a gap, not a waiver** | No run was taken, and the search filter changed: a chunk whose corpus record is missing is found again. Ranking and embedding did not change, and this benchmark has no such chunk. 2027.1.0's row measures the tree that includes it. |
| `2027.1.0` | **memory row only** | The memory open axis above, measured on `2026.12.7-1394-g842a42178` (n=3). Recall is lower than 2026.11.7's, and this release's code is not the cause (row 18). **No agent row, and this is a gap, not a waiver:** the release changes what agents are told and which tools they get, and no agent arm was run on it. |
| `2027.1.1` | none | No run was taken. The release has fixes only and changes no ingestion, embedding, retrieval or scoring code, and neither the agent image nor the shipped prompts and workflows. Two changes can reach an agent's run: a model answer that breaks off is asked for again, and a message from the chat reaches a running task. Neither was measured here. |

A missing row stated as missing is honest. An absent row is not — which is the whole
reason this section exists.
