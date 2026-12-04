# Run a model comparison

Compare two models on Vornik's agent benchmark: the same tasks, the same
harness, two arms, and a scoreboard that refuses to compare what is not
comparable. How the benchmark works and what it does not measure:
[How the agent benchmark works](../benchmarks/methodology.md).

A full pass is long. The [published agent results](../benchmarks/results.md)
ran 30 tasks × 3 repeats in about 10 hours per arm on one GPU (a median of
about 5 minutes per run). A difference you can trust needs 10 repeats per
task (fewer gives no usable σ), so plan for days, not hours. Start with
`--smoke`.

## 1. A bench daemon, not your production one

Work from a checkout of the repository and build the CLI from it:
`go build -o /tmp/vornikctl ./cmd/vornikctl` (the script says so if the
`vornikctl` it finds lacks `bench agent`).

The harness writes tasks, workspaces and memory. Run a second Vornik daemon
for it, with its own database, listener and config tree holding only
autonomy-off projects. The script's defaults expect that daemon on port 8090
with its config in `~/.config/vornik-bench/`; `--daemon-config`,
`--daemon-binary` and `--workspace` point it elsewhere.

```bash
export VORNIK_URL=http://127.0.0.1:8090        # the bench daemon
export VORNIK_API_URL="$VORNIK_URL"            # vornikctl reads this one
export VORNIK_COMPANION_TOKEN=<a key from: vornikctl companion grant -p agentbench --client claude-code ...>
export VORNIK_BENCH_DSN="host=... dbname=... user=... password=... sslmode=disable"   # the bench database
```

The script refuses to run against a database other than the one the bench
daemon writes.

## 2. Prove the pipeline

```bash
scripts/agentbench-reproduce.sh --smoke
```

One task, one run. Fix whatever it reports before spending a full pass.

## 3. Write a pre-registration

Copy one from `preregistrations/` in the `agentbench` package of the
repository's `internal` directory. Edit it before
you run anything: the two arms, the metric, the difference worth detecting
(δ) and the repeats it needs. The harness records its hash in every journal,
and `calibrate` and `noise-floor` refuse a journal whose pre-registration was
edited after the run.

## 4. Run both arms

**One command, when one endpoint serves both models.** When the bench
daemon's agent endpoint (`VORNIK_BENCH_MODEL_ENDPOINT`, …/v1) serves both
models, as a LiteLLM proxy or another gateway does, one command runs both
arms and compares them:

```bash
export VORNIK_BENCH_MODEL_ENDPOINT=http://<gateway>/v1
export VORNIK_BENCH_MODEL_API_KEY=<key, if the endpoint needs one>
scripts/agentbench-reproduce.sh --compare-models <model-a> <model-b> \
    --tasks <the task set, e.g. polyglot-go-python-v3-measure.json> --repeats 10 --out runs/compare
```

It checks that the endpoint serves both models, then, for each arm, pins
every role of the bench swarm to that model, reloads the bench daemon,
runs the arm, and restores the swarm file. After every batch it checks
that the endpoint really served the pinned model, and stops if not. When
both arms finish it runs `compare` and saves the result as `compare.txt`.
Without `--preregistration` it writes one, sized from `--target-delta`
(default 0.10). Unless you give `--sigma-d` and `--sigma-n` from your own
noise floor, it borrows the noise measured on the v3 set and says so. To
resume after an interruption, run the same command again with the same
`--out`: finished batches are kept. After a hard kill, the swarm file is still pinned; restore it
before other work:

```bash
vornikctl bench agent pin-swarm --swarm-file <bench config>/configs/swarms/dev-swarm.md \
    --keep <out dir>/swarm.orig.md --restore
vornikctl config reload
```

**By hand, when a server holds one model at a time.** Configure the bench
daemon's agent model for the first arm and run it; change the model,
restart the bench daemon (or the model server), and run the second. Each
run writes its journals under `./agentbench-runs` (`--out` moves it):

```bash
scripts/agentbench-reproduce.sh --arm baseline  --preregistration my-prereg.json --repeats 10 --out runs/baseline
scripts/agentbench-reproduce.sh --arm candidate --preregistration my-prereg.json --repeats 10 --out runs/candidate
```

`--repeat-batch` splits a long pass into chunks that journal separately, and
`--budget-tokens` caps what a pass may spend against a prepaid provider. The
script's header lists every option.

## 5. Read the result

An arm is a directory of batch journals, one per task batch. Every reader
takes them:

```bash
vornikctl bench agent report  <journal>                    # one batch's scoreboard
vornikctl bench agent rollup  runs/baseline               # one arm: cost, efficiency, accuracy, success rate
vornikctl bench agent compare runs/baseline runs/candidate # the difference, or a refusal
```

`compare` merges each directory's journals first and refuses two arms that
differ in more than the axis you pre-registered. A refusal is a result: it
says the runs measured different things. Metric `acceptance_pass_rate`
compares the share of task runs that pass the hidden tests;
`task_success_rate` compares runs the workflow finished.

## What a comparison does not tell you

- It measures these tasks, with this harness, on your machine.
- A task set published before a model was trained may be in its training
  data; prefer the newest set for a decision.
- Fewer than 10 repeats gives no usable σ; the gate refuses to decide on it.
