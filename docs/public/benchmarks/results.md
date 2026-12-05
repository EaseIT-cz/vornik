# Results by release

Every result Vornik publishes, with its spread and what it does not show.
Rows are never edited after a release ships: a regression shows as a worse
next row, not a changed old one. A mean without its standard deviation is not
a result, because two systems whose intervals overlap have not been separated.

| Benchmark | Latest | Result | Section |
|---|---|---|---|
| Memory retrieval, LongMemEval, 120 items, cold corpus | 2026.11.7 | recall 0.9851, precision 0.9854, MRR 0.9958, sd 0.0000 (unchanged since 2026.9.4) | [cold axis](#longmemeval-retrieval-all-six-abilities-tier-2-cold-corpus) |
| Agent learning on a small open-weight model (Enterprise) | `2026.11.7-13` | instincts: not significant on tokens per run (95% CI -373,396 to +27,744); healing: no gain; both on (arm D): no better than the baseline; study ended 2026-12-04 | [below](#agent-learning-instincts-and-healing-on-a-small-open-weight-model-2026-11) |
| Agent quality, open-weight model on one GPU | `2026.10.7-94` (in 2026.11.1) | 89 to 90 of 90 tasks; €1.34 to €1.40 of electricity per run | [below](#agent-quality-a-4b-active-open-weight-model-on-one-gpu-2026-10-31) |
| Agent quality, first scored arm | 2026.9.0 | 30 tasks, 100% task success, 9.7% of steps produced no output | [history](results-history.md#agent-quality-202690-first-scored-arm) |
| Judged accuracy and the judge's noise | 24 items × 10 runs | accuracy 0.8241, sd 0.0340: a gate needs ±10.2 points | [tier 1](#longmemeval-judged-accuracy-tier-1-and-the-judges-noise-floor) |

## Agent learning — instincts and healing on a small open-weight model (2026-11)

**Result.** On `gemma-4-26b-a4b`, a 26B model with about 4B parameters active
per token, run locally on one GPU, neither of Vornik's learning features made a
difference this study could confirm. The **instinct layer** (Enterprise), which
learns from the deployment's own history, leaned towards **19% fewer tokens per
run** (a mean of 172,826 fewer) and a slightly higher hidden-test pass rate,
but the 95% interval includes no change. **Workflow healing** (Enterprise; the
Autonomy Black Box's learner, which proposes, tests and promotes changes to a
workflow) promoted two changes to the pipeline and moved
nothing. The study was pre-registered; the result is published as measured.
It ended on 2026-12-04 after a fourth arm, D, with both features on, which was
no better than the baseline either: see [how the study
ended](#how-the-study-ended-arm-d-2026-12-04).

Measured on `2026.11.7-13-gb1920cb86`. Each arm ran the 41 measured tasks of
`polyglot-go-python-v1` three times (123 runs per arm). The learning arms
first ran a separate warm-up set of 28 tasks three times, then froze what they
had learned before the measured pass; a hash of the learned state, taken at
the freeze, was verified unchanged after the measured pass.

Runs, hidden tests and tokens are over the 123 measured runs per arm (mean
and median over those runs). Cost and tool calls are the harness's rollup,
over every execution those runs made: a run takes more than one execution
when a step is retried (A 199, B 197, C 213).

Each setting has two effects, measured against the baseline (arm A): on
tokens per run, and on hidden tests passed. Turning instincts on (B) moved
them in opposite directions: 18.6% fewer tokens per run and 23.4% more
hidden tests passed (17.1% of runs to 21.1%, 4.0 points). Healing (C) used
3.5% more tokens and passed 9.4% more (1.6 points). None of the four
changes clears noise: the tokens' 95% intervals are in the comparison table
below, and the per-task sign tests on hidden tests passed (B p = 0.55, C
p = 0.77) in [how the study ended](#how-the-study-ended-arm-d-2026-12-04).

![Each setting's two effects, 123 runs per arm. Bars, hidden tests passed (left axis): A baseline 17.1%, B instincts 21.1%, C healing 18.7% of runs. Dots, tokens per run (right axis): A 929K, B 756K, C 961K.](../assets/benchmark-learning-effects.svg)


| Arm | Runs finished | Hidden tests passed | Tokens per run (mean / median) | Priced cost, whole arm | Tool calls per execution |
|---|---|---|---|---|---|
| A, baseline (learning off) | 52% | 17.1% | 928,904 / 521,008 | $52.47 | 68.5 |
| B, instincts | 63% | 21.1% | 756,078 / 538,653 | $42.38 | 55.3 |
| C, healing *(exploratory, see below)* | 59% | 18.7% | 960,977 / 617,318 | $53.86 | 66.2 |

**The pre-registered test.** The metric was tokens per run on the measured
set: the mean of each task's three runs, paired by task (41 pairs), two-sided
at α 0.05, with a target effect of 114,200 tokens. A token saving that lowered
the hidden-test pass rate would count as a loss.

| Comparison | Mean difference, tokens per run | 95% interval | Tasks cheaper / dearer | Result |
|---|---|---|---|---|
| B − A | -172,826 (median -94,601) | -373,396 to +27,744 | 25 / 16 (sign test p 0.21) | not significant (t -1.74) |
| C − A *(exploratory)* | +32,072 | -141,297 to +205,442 | 16 / 25 | no difference |
| C − B *(exploratory)* | +204,899 | -10,135 to +419,932 | 15 / 26 | no difference |

B's hidden-test pass rate (21.1%) is not below A's (17.1%), so the guard
holds: the lean towards fewer tokens did not cost quality. Paired by task and
repeat, hidden tests were passed only by B in 12 runs and only by A in 7
(p 0.36), and runs finished only by B in 36 and only by A in 23 (p 0.12).

**What the numbers show, and do not.**

- **The study was too small for the effect it found.** It was sized on a
  per-task spread of 260,800 tokens; the measured spread was 635,465. At that
  spread, 41 tasks resolve only an effect of roughly 280,000 tokens per run, so
  a real saving of 19% could not have been confirmed here.
- **The saving, if real, is in the expensive runs.** The paired-by-task median
  falls by less than the mean (-94,601 against -172,826), and the per-run
  median is slightly higher under instincts (538,653 against 521,008), so
  instincts would be preventing runaway runs rather than making every run
  cheaper.
- **Arm C is exploratory.** It ran later, on build `d03f91fec`, because its
  first attempts were invalidated (a frozen-learning marker from the previous
  arm survived, and the healing judge needed a model of another family). The
  pre-registration pins one build for every arm, and the harness refuses to
  compare runs from two builds, so C's rows are shown for completeness and
  support no claim.
- **Healing learned little.** During C's warm-up it ran 6 healing rounds:
  3 candidates, 3 trials (2 passed), 2 promotions. Arm B learned 27 instincts.
- **One small model, one task set.** These figures say nothing about a
  stronger model. A separate pre-registered study of all four arms on
  `Qwen4-35B-A3B` started on 5 December.

**A stopped follow-up.** A second study started on a larger task set (137
tasks) on 2 December. Its first arm, instincts plus healing (arm D),
completed two repeats, and we stopped the study before its baseline arm ran,
because the results so far showed no gain worth the five more days. Without
its own baseline the arm is not a comparison, so it is not in the tables
above; its figures, set against this study's arms on the tasks the two
share, are in [how the study ended](#how-the-study-ended-arm-d-2026-12-04).
Its journals are archived with this study's.

**Setup.** Model: `gemma-4-26b-a4b`, GGUF, on llama.cpp with native tool calls
and one slot, on one GPU; the server was not restarted between arms. Daemon,
harness and agent image from one commit for A and B. Prices are the bench's
price list for the tokens on a hosted model; the model ran locally.
Evidence: [`learning-2x2-gemma4-A.rollup.json`](evidence/learning-2x2-gemma4-A.rollup.json),
[`-B`](evidence/learning-2x2-gemma4-B.rollup.json),
[`-C`](evidence/learning-2x2-gemma4-C.rollup.json) (the harness's own figures),
and [`learning-2x2-gemma4-paired.json`](evidence/learning-2x2-gemma4-paired.json)
(every task's mean per arm, the pre-registered tests and the run-paired
counts above, recomputable from it alone).

### How the study ended: arm D (2026-12-04)

**Result.** With both features on (arm D), the healing learner (the
Autonomy Black Box's) acted. In D's warm-up it made 14 attempts to generate
a change, 8 of which failed; of the 6 candidates it produced, 5 reached a
trial, 3 passed and 3 were promoted. The healing-only arm C had promoted two changes that moved
nothing. D was still no better than the baseline. The study was
stopped on 2026-12-04 after D's two complete repeats (a third was abandoned
at 14 of 137 tasks); arms A, B and C were
not re-run on D's build, and the next full study runs on a different model.

D ran on the 2026.12.0 build, on a larger task set (137 tasks, 2 repeats);
A, B and C ran on `2026.11.7-13-gb1920cb86` with the 41-task set. Only 25
tasks are in both, so the comparison with A is on those 25 and crosses
builds.

| Arm | On | Finished | Passed hidden tests | Per task vs A (sign test) |
|---|---|---|---|---|
| A | baseline | 52% | 17% | n/a |
| B | instincts | 63% | 21% | better on 7, worse on 4, p = 0.55 |
| C (exploratory, see above) | healing (blackbox) | 59% | 19% | better on 7, worse on 5, p = 0.77 |
| D, the 25 tasks shared with A | both | 43% | 18% (A on the same tasks: 19%) | better on 4, worse on 6, p = 0.75 |
| D, all 137 tasks | both | 55% and 56% (repeats 1 and 2) | 34% and 39% | no baseline on this set |

Tokens per execution on the 25 shared tasks (mean, then median): A 530K
(393K), B 457K (366K), C 527K (378K), D 422K (343K). D's lower figure comes
with more runs ending unfinished at the checkpoint recovery step, so it is
not an efficiency gain.

D's two repeats gave the same pass or fail verdict on 109 of 137 tasks (80%),
with a 4-point spread in the pass rate. That spread is about the smallest
difference a comparison on this task set could detect.

**What it does not show.**

- An effect in either direction: none of the gaps above clears noise, so
  "instincts help" remains a hypothesis.
- A clean comparison for D: D ran a newer harness and build on a larger task
  set, and shares only 25 tasks with A. A baseline on D's build was given up
  when the study stopped.
- Anything about a stronger model: gemma4-26b (Q4_K_M, llama.cpp, one RTX
  3090) is a small local model.

**What the next study changes.** All four arms run on one build and one task
set (the 137-task set), baseline first. Before arm C is measured, a check
confirms the blackbox can propose on that model, since an arm whose switch
never acts measures nothing. Two repeats per task, which this set showed to
be enough. The claim is pre-registered with finish rate and tokens per
finished task beside the hidden-test pass rate, since instincts' lean shows
mostly in finishing.

## Agent quality — a 4B-active open-weight model on one GPU (2026-10-31)

**Result.** On one RTX 3090 workstation, `gemma-4-26b-a4b` completed 89 to 90
of 90 software tasks through Vornik's multi-agent `dev-pipeline`. The
electricity for a full run cost €1.34 to €1.40. The bench's price list puts the
same tokens on a hosted model at about $20.

Measured on `2026.10.7-94-g3246baad0`, which is part of 2026.11.1. The run was
made twice: once without container hardening (OFF) and once with a read-only
agent root filesystem and a 2,048-process limit (ON).

| | OFF | ON |
|---|---|---|
| run slots passed (30 tasks × 3 repeats) | 90 of 90 | 89 of 90 |
| acceptance suites passed (12 graded) | 9; 3 did not compile | 11; 1 did not compile |
| expected files produced | 76 of 90 | 79 of 90 |
| schema conformance (share of steps whose output matched the required structure) | 0.965 | 0.973 |
| tool-call validity | 1.000 | 1.000 |
| steps with no output | 3.0% | 3.5% |
| tokens per task | 324,067 | 325,975 |
| wall time per run (median) | 5.1 min | 4.6 min |
| run window | 9.94 h | 9.63 h |
| energy, model host | 3.87 kWh (389 W average) | 3.69 kWh (383 W average) |
| electricity cost | 34.18 CZK (€1.40) | 32.58 CZK (€1.34) |
| priced cost on a hosted model | $20.88 | $19.75 |

**Setup.** Model: `gemma-4-26b-a4b` (26B parameters, about 4B active per
token), GGUF Q4_K_M, served by llama.cpp with native tool calls, 131,072-token
context, about 141 tokens/s decode. Vornik's daemon, harness and agent image
were built from one commit. The task set is `dev-swarm-tasks-v1`: 20
`dev-pipeline` and 10 simple-workflow tasks, each run 3 times.

**Energy.** Metered at the model host's wall socket over each run window. The
meter covers the model host only, not the machine running Vornik. Priced at
8.83 CZK/kWh (36.26 euro cents): Eurostat's Czech household electricity price
for H1 2026, all taxes and charges included (`nrg_pc_204`), at the Czech
National Bank rate of 30 October 2026. Hardware cost is not included.

**What the numbers show.**

- **Vornik carries a small model to completion.** Malformed output was caught
  and re-asked (about one schema retry per run). Every step that produced
  nothing was recovered by a retry. No tool call was malformed.
- **Finishing is not the same as being right.** Task success says the
  pipeline finished. Only 4 of the 30 tasks carry an acceptance suite, so the
  correctness signal is 9 of 12 (OFF) and 11 of 12 (ON): mostly right, not
  always, on a small sample.
- **The hardening costs nothing measurable.** The one ON slot that failed
  was a model loop and two step timeouts; the daemon log of the whole arm has
  no read-only filesystem or process-limit error. One slot in 90 is not
  distinguishable from noise (Fisher's exact test, p = 1.0). Energy per hour
  differed by 1.5%.

**What this does NOT establish.**

- **No ranking against other models or the 2026.9.0 row.** The model, the
  hardware and the harness version all differ, and no comparison was
  pre-registered.
- **No noise floor.** One run per arm, three repeats per task.
- **One OFF slot was run twice.** The harness refused to start it because the
  previous task's failure left files in the workspace (a known harness
  gap), so it never reached a container. It was re-run on the same commit and configuration, outside the
  metered window, and passed.
- **Reproducible since 2026-11-15.** The task set and its answer key were
  not published when this row was; they are now, with the pre-registrations
  and the reproduce script ([how to reproduce this row](../guides/run-a-model-comparison.md)).
- **The electricity price is a national household average.** A different
  tariff changes the cost in proportion.

## LongMemEval — retrieval, all six abilities (tier 2, cold corpus)

**Latest: unchanged since 2026.9.4.** The cold axis has given recall 0.9851,
precision 0.9854 and MRR 0.9958 (sd 0.0000, three deterministic runs) on
fourteen releases from 2026.9.4 to 2026.11.7: fifteen rows, each with a
fresh key. The per-release table, what each row was measured for and what it
does not show, is in the [results history](results-history.md#longmemeval-retrieval-all-six-abilities-tier-2-cold-corpus);
the run command is in the [methodology](methodology.md#reproduce-the-memory-retrieval-run).

```mermaid
xychart-beta
    title "Context recall on the cold axis, major releases (n=3 each, sd 0.0000 from 2026.9.4)"
    x-axis ["2026.8.8", "2026.9.4", "2026.10.7", "2026.11.7"]
    y-axis "context recall" 0.95 --> 1.0
    line [0.9900, 0.9851, 0.9851, 0.9851]
```

**Not measured since 2026.11.7.** No LongMemEval run was taken for
2026.11.8, 2026.12.0 or 2026.12.1; the history's
[releases with no row](results-history.md#releases-with-no-row-and-why) says
why for each. The figures above are 2026.11.7's.

**Where it loses.** `multi-session` is the only ability that misses recall,
and which items it misses changes from run to run; `temporal-reasoning` has
the lowest precision. The per-ability table is in the
[results history](results-history.md#longmemeval-retrieval-all-six-abilities-tier-2-cold-corpus).

**Dataset:** LongMemEval v1-cleaned (`xiaowu0162/longmemeval-cleaned`,
September 2025), `longmemeval_oracle.json`, `sha256
821a2034d219ab45846873dd14c14f12cfe7776e73527a483f9dac095d38620c`.
**Budget:** `max_tokens=4096`. **Judge:** none.

## LongMemEval — judged accuracy (tier 1) and the judge's noise floor

**A judged number needs the judge's own variance first**, or a "win" cannot
be told apart from the judge disagreeing with itself. Ten identical runs,
same items, same models, warm corpus:

| Metric | Mean | sd | Min | Max | Narrowest defensible gate (3σ) |
|---|---|---|---|---|---|
| **judged accuracy** | **0.8241** | **0.0340** | 0.7500 | 0.8750 | **±0.1020** |
| context recall | 0.9764 | 0.0059 | 0.9722 | 0.9861 | ±0.0176 |
| context precision | 0.9410 | 0.0000 | 0.9410 | 0.9410 | exact |
| MRR | 0.9917 | 0.0108 | 0.9792 | 1.0000 | ±0.0323 |

n=10 runs × 24 `temporal-reasoning` items, key `a2fd4d245b21`. **Judge:**
`gemma4:31b`. **Answerer:** `gpt-oss:120b`, a different model family, so the
judge does not grade its own output. Both open-weight, version-pinned and
served by one provider (Ollama Cloud); a multi-provider router would add
variance to the number being measured.

- **Accuracy moved between 0.750 and 0.875 with nothing changed** but the
  models' sampling: 3 of 24 items flipped. A tier-1 gate needs ±10.2 points,
  wider than most real improvements. That is why tier 2 leads: on the same
  runs, context precision was exactly constant.
- **Context recall varies here (sd 0.0059) but not in tier 2.** These runs
  use the system as shipped, with the LLM reranker in the path; tier 2 uses
  the reranker-free path.

```bash
export VORNIK_BENCH_LLM_URL=https://ollama.com/v1
export VORNIK_BENCH_LLM_KEY=<your key>
for i in $(seq 1 10); do
  vornikctl bench memory run --system vornik --dataset longmemeval \
    --dataset-path ./longmemeval_oracle.json \
    --database <your-bench-db> --i-know-this-wipes <your-bench-db> \
    --answer-model gpt-oss:120b --judge-model gemma4:31b \
    --category temporal-reasoning --max-items 24 --max-tokens 4096 \
    --run-dir ./jv-$i
done
vornikctl bench memory aggregate ./jv-*
```

About 4.5 minutes per run on the reference deployment; the first run is
slower because it ingests the corpus.

### Comparison: hindsight 0.9.0, same items, same budget

Same machine, same six `temporal-reasoning` items, each system as it ships
(own reranker on), both cold (store or bank cleared before every run):

| System | Context recall | Context precision | MRR | Runs |
|---|---|---|---|---|
| Vornik | 1.0000 ±0.0000 | **0.9444 ±0.0000** | **0.9444 ±0.0481** | n=3 |
| hindsight 0.9.0 | 1.0000 ±0.0000 | 0.6806 ±0.0833 | 0.7292 ±0.1250 | n=4 |

- **Recall ties at 1.000.** This oracle subset has about three sessions per
  item; the full `longmemeval_s` has 38 to 62, where recall should separate
  the systems.
- **Vornik's retrieved set is tighter and better ordered** (precision 0.944
  against 0.681, MRR 0.944 against 0.729); hindsight reaches the same recall
  by returning more.
- **hindsight varies between runs** (precision sd 0.083, MRR sd 0.125, MRR
  0.667 to 0.917 over four runs) because an LLM consolidates its memories at
  ingest, so its corpus differs each time. A single hindsight run cannot be
  quoted; a gate on it would need ±0.375 MRR. Vornik's ingest is chunk and
  embed, with no model deciding what is stored.
- **Caveats.** n=6, one ability: a smoke-scale baseline, not a ranking. Both
  arms are `retrieval_path_unverified` (rerankers on). hindsight's extraction
  model was pinned to `google/gemma-4-26b-a4b-it`, with its bundled local
  embedder and reranker; Vornik used its configured local embedder. Without
  deleting hindsight's bank between runs its precision fell from 0.806 to
  0.639 on an identical repeat.

## Community submissions

Anyone can submit an agent benchmark run; [Submit a result](submit.md) says
how. Each submission is checked automatically and, for a higher level,
reproduced on a sample by someone else. The table is generated from the
submissions at each docs build.

**What no check proves.**

- The checks prove that the claimed verdicts are what the hidden tests give
  on the submitted files, and that the scores follow from the journal. They
  cannot prove which model wrote the files: a submitter could run a stronger
  model and name a weaker one. A reproduction tests that, statistically.
- They cannot prove the journal was the submitter's only run: someone could
  run many times and keep the best. The submission states how many runs were
  made; that is a declaration, not a proof.
- Two GitHub accounts can belong to one person. Requiring a different
  account for a reproduction raises the cost of a fake one; it does not rule
  one out.
- A hosted model's training cutoff is what its vendor says. The cut date
  shows when a task set became public, not whether a model saw it.
- Until the checks run in CI, a maintainer runs them and commits the
  results to Vornik's own repository; the **Verified by** column names who.

Levels: **checked** (every check passed), **reproduced**, **not
reproduced** or **inconclusive** (from the newest reproduction by another
account), and **unverified** (no passing check, or the submission changed
after it). The scaffold column keeps a single-agent baseline apart from a
swarm run; the two are not comparable.

<!-- submissions:start -->
No community submissions yet.
<!-- submissions:end -->

