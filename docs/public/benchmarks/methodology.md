# How the agent benchmark works

The agent benchmark measures whether Vornik's control logic carries work to a
correct finish with a given model. It records what the lead role granted,
whether roles produced output in their schemas, whether agents called tools
correctly, and whether the task's own acceptance check passed. It does not measure what a
model knows. Results: [Results by release](results.md). To run it yourself:
[Run a model comparison](../guides/run-a-model-comparison.md).

Everything it uses is in the open repository: the harness (`vornikctl bench
agent`), the task sets with their answer keys and tripwires, the
pre-registrations, and the script that runs an arm end to end
(`scripts/agentbench-reproduce.sh`). The task sets are in `tasksets/` and the
pre-registrations in `preregistrations/`, both in the `agentbench` package of
the repository's `internal` directory.

## What one run measures

A run is one **arm**: one model and one configuration, over one task set,
each task repeated *n* times. For each task run the harness records:

- **task success**: the task's acceptance check passed;
- **tool grant**: the lead granted the tools the task demonstrably needed;
- **schema following**: each role's output matched its declared schema;
- **tool use**: agents called real tools with valid arguments;
- **cost**: tokens and money, per run and per success (`bench agent rollup`).

The scores come from the run's ledger, not from what an agent says about its
own work. A score the system under test authors is refused as a gate metric.

## The rules that keep a number honest

1. **Pre-registered.** An arm runs only against a committed pre-registration
   that states, before the run, the arms, the metric, the difference worth
   detecting (δ) and the number of repeats it needs. The run journal records
   the pre-registration's hash, and every reported figure prints it. Choosing
   what to compare after seeing results is the line between a benchmark and
   a press release.
2. **σ with its n.** Every published number carries its standard deviation
   and the number of runs it came from. The harness will not gate on a σ
   from fewer than 10 runs.
3. **Comparable or refused.** `bench agent compare` refuses two arms that
   differ in more than the axis under test.
4. **Losses are published.** A worse result is a new row, published like a
   better one.
5. **Append-only results.** A published row is never edited; a regression
   shows as a worse next row. `make lint` fails a change that edits or
   removes a published row of [results.md](results.md).

## An endpoint outage is not the model's failure

A run whose model calls hit a rate limit, a provider error or an open
circuit breaker is recorded with those failures, by code, from the daemon's
own record of each failed call; nothing a provider wrote is stored. The
reproduce script re-runs a measured batch that hit one, up to
`--upstream-retries` times (2 by default), and keeps the set-aside journal
beside the batch as evidence. A batch still affected after that is kept in
the result and flagged, never dropped, because dropping it would favour the
tasks the endpoint served easily. A warm-up batch is never re-run. `rollup`
and `compare` print how many task runs hit upstream errors, or that a run
was made on a daemon too old to record them. Name this rule in your
pre-registration, so a re-run is decided before the result.

## Comparing two runs

`bench agent compare` sets two arms side by side and refuses a pair that
differs in more than the axis you pre-registered: a refusal says the runs
measured different things. Two tools help you judge a difference:

- **Calibration** (`bench agent calibrate`), from a repeated run: a task that
  passes every repeat is saturated and cannot show a difference; a tripwire
  task must always pass, and any failure alarms.
- **Noise floor** (`bench agent noise-floor`), from two arms with the same
  configuration: the difference two identical runs show by chance.

`bench agent gate` answers **PASS**, **FAIL** or **REFUSED** against a
pre-registered policy, for anyone who wants a yes or no. REFUSED means the
evidence cannot decide (too few runs, a saturated task, an incomparable arm),
never a pass. Vornik does not gate its own releases on this benchmark: its
tests and CI lanes do that.

## The task sets and contamination

A published task set can be trained against, so a model released after it
may have seen it. Every task set and its acceptance suites are published the
day the set is cut; none is kept private. Every run records the day its set
was published (its cut date), and `bench agent report` prints it, with a note
when the run began before it, so you can compare it with a model's training
cutoff (a vendor's stated cutoff cannot be checked). A set you edited has no
cut date: that content was never published. Prefer the newest set for a
decision. The native memory gold set
is not published: it is built from private design documents. The public
memory benchmarks are LongMemEval and LoCoMo.

## What these numbers do not tell you

- **They are this harness's tasks.** They exercise Vornik's swarms (coding,
  assistant and companion workflows), not general reasoning, chemistry or
  mathematics.
- **They name their model and machine.** A figure measured on one GPU with
  an open-weight model says nothing about a hosted model, and the reverse.
- **A published set may be contaminated** for a model trained after its
  publication; use the newest set for a gate.
- **Small n is small.** Every result states its repeats.

## Reproduce the memory retrieval run

Run against a bench daemon, never production: the run
bulk-writes and clears the store.

```bash
# Mint the token against the bench daemon:
#   VORNIK_API_URL=<daemon> vornikctl companion grant \
#       --project bench --client claude-code --memory-all
export VORNIK_URL=<your-bench-daemon>
export VORNIK_COMPANION_TOKEN=<companion key with memory_read + memory_write>
export VORNIK_BENCH_DSN=postgres://<user>:<pass>@<host>:5432/<your-bench-db>?sslmode=disable

curl -sLO https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/main/longmemeval_oracle.json
vornikctl bench memory run --system vornik --dataset longmemeval \
    --dataset-path ./longmemeval_oracle.json \
    --dataset-sha256 821a2034d219ab45846873dd14c14f12cfe7776e73527a483f9dac095d38620c \
    --database <your-bench-db> --i-know-this-wipes <your-bench-db> \
    --tier2-only --accept-unverified-path \
    --our-extraction-model "<the embedder the daemon reports>" \
    --recall-method context-assembly \
    --max-items-per-category 20 --max-tokens 4096 \
    --run-dir ./run-$i          # repeat for i in 1 2 3
vornikctl bench memory aggregate ./run-*
```

- **The harness reads `VORNIK_URL` and `VORNIK_COMPANION_TOKEN`.**
  `vornikctl`'s own `VORNIK_API_URL` and `VORNIK_API_KEY` are a different
  pair; setting only those aims the run at `http://localhost:8080`, which on a
  single host is production. The database guard is the last line of defence.
- **`--our-extraction-model` must match what the daemon embeds with**, or the
  run is refused. Read it from `whoami` (`embedder`); the key uses
  `<provider>/<model>@<dimensions>d`, for example
  `openai/qwen3-embedding:0.6b@1024d`. Leaving it unset is what made the
  2026-09-08 run's key partial.
- **Set `memory.reranker.enabled: false` on the daemon under test.**
  `--tier2-only` stops requesting the reranked path but cannot disable it, and
  refuses the run if a rerank happened. An LLM reranker reorders results
  between identical runs.
