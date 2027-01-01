# Run a model comparison

Compare two models on Vornik's agent benchmark: the same tasks, the same
harness, two arms, and a scoreboard that refuses to compare what is not
comparable. How the benchmark works and what it does not measure:
[How the agent benchmark works](../benchmarks/methodology.md). To publish your
result: [Submit a result](../benchmarks/submit.md).

A full pass is long. On one GPU a measured run takes 3 to 8 minutes, so 137
tasks × 3 repeats is about two days per arm. A difference you can trust
needs enough tasks and repeats for the δ you pre-register (step 3 sizes it).
Start with `--smoke`.

*This guide was revised in December 2026 after a community contribution: a
first model comparison run end to end from it, which reported each step
that was unclear or blocking.*

## 1. A bench daemon, not your production one

The harness writes tasks, workspaces and memory, so it needs a second
Vornik daemon of its own. Set it up once:

1. **Build from a plain clone**, not a `git worktree`: Go stamps
   `vcs.revision` only in a plain clone, and the preflight refuses a binary
   without it. `make build` only compiles; build the two binaries
   explicitly:

   ```bash
   go build -o ~/.local/bin/vornik-bench ./cmd/vornik
   go build -o ~/.local/bin/vornikctl    ./cmd/vornikctl
   ```

2. **A PostgreSQL database** whose name starts with `agentbench_`, used by
   nothing else.
3. **A config tree** (the script expects `~/.config/vornik-bench/config.yaml`;
   `--daemon-config` points elsewhere) with:
   - its own listener (the script expects port 8090) and API keys;
   - `bench.instance: true` (required, with the `agentbench_` database,
     before any `bench.learning` key is accepted);
   - `runtime.agent_llm` pointed at the model endpoint the arms use;
   - a project `agentbench` on the `dev-swarm` swarm, autonomy off.
4. **Run it** as a unit or a process of its own, and point the script at it:

```bash
export VORNIK_URL=http://127.0.0.1:8090        # the bench daemon
export VORNIK_API_URL="$VORNIK_URL"            # vornikctl reads this one
export VORNIK_COMPANION_TOKEN=<a key from: vornikctl companion grant -p agentbench --client claude-code ...>
export VORNIK_BENCH_DSN="host=... dbname=agentbench_... user=... password=... sslmode=disable"
export VORNIK_BENCH_BINARY=~/.local/bin/vornik-bench   # the daemon binary the arm records
```

The script refuses a database other than the one the bench daemon writes.

**What the script builds for you.**
- **The scorer:** it builds `vornikctl` from the checkout it runs in, unless
  `VORNIK_CTL` names one to use instead.
- **The agent image:** it builds and pins `ghcr.io/easeit-cz/vornik-agent:bench`
  from the checkout and refuses swarm roles that name another image, so
  the bench swarm's `image:` lines must name that tag.
  `VORNIK_BENCH_AGENT_IMAGE` names another image, and
  `VORNIK_BENCH_SKIP_IMAGE_BUILD=1` measures an image you already built.

## 2. Prove the pipeline

```bash
scripts/agentbench-reproduce.sh --smoke
```

One task, one run. Fix whatever it reports before spending a full pass.

## 3. Write a pre-registration

For a comparison of two models, let the harness write it:

```bash
vornikctl bench agent comparison-preregistration --arms model-a,model-b \
    --tasks <task set> --repeats 3 --target-delta 0.10 --out prereg.json
```

It sets the metric (`acceptance_pass_rate`), the independent axis
(`models`) and the pairs the δ needs. Without `--sigma-d` and `--sigma-n`
from your own noise floor it borrows the noise measured on the v3 set, and
its rationale says so. The harness records the pre-registration's hash in
every journal and refuses one edited after the run.

The axes a pre-registration may declare are `harness_version`, `models`,
`agent_images`, `context_policy`, `probes`, `scaffold`, `learning` and
`role_max_tokens`.

## 4. Run both arms

**One command, when one endpoint serves both models.** When the bench
daemon's agent endpoint serves both models, as a LiteLLM proxy or another
gateway does:

```bash
export VORNIK_BENCH_MODEL_ENDPOINT=http://<gateway>/v1
export VORNIK_BENCH_MODEL_API_KEY=<key, if the endpoint needs one>
scripts/agentbench-reproduce.sh --compare-models <model-a> <model-b> \
    --tasks <task set> --repeats 3 --out runs/compare
```

It checks that the endpoint serves both models, then, for each arm, pins
every role of the bench swarm to that model, reloads the bench daemon, runs
the arm, and restores the swarm file. After every batch it checks the
endpoint served the pinned model, and stops if not. When both arms finish it
runs `compare` and saves `compare.txt`. To resume, run the same command with
the same `--out`: finished batches are kept. After a hard kill the swarm
file is still pinned; restore it before other work:

```bash
vornikctl bench agent pin-swarm --swarm-file <bench config>/configs/swarms/dev-swarm.md \
    --keep <out dir>/swarm.orig.md --restore
vornikctl config reload
```

**A reasoning model needs room.** Each role's reply cap is `maxTokens` in
the swarm file (2048 to 16384 in `dev-swarm`). A reasoning model spends part
of it on hidden reasoning and can hit it often. `--role-max-tokens N` raises
every role below N to N, for both arms, so they keep identical caps;
`compare` prints them. `runtime.agent_llm.model_limits.<model>.reasoning`
(`off` to `max`) is sent as `reasoning_effort`, which some gateway routes
ignore, and a model may treat neighbouring levels as the same: check your
provider. `reasoning_budget_tokens` beside it caps the thinking in tokens on
servers that take it; keep it below the reply cap. `compare` prints both.

**By hand, or in parallel on two daemons.** When a server holds one model
at a time, or you want both arms at once, give each arm its own bench
daemon. Two daemons need distinct ports, databases, config trees and
workspaces; one agent image can serve both. What may differ between the two
configs is the serving layer: `chat.provider`, `chat.endpoint`, `chat.model`,
`chat.router` and `runtime.agent_llm`'s endpoint, key, model, tiers and
`model_limits`. Keep every other setting equal, or `compare` refuses the
pair on `config_sha256`:

```bash
scripts/agentbench-reproduce.sh --arm model-a --preregistration prereg.json --repeats 3 --out runs/model-a
scripts/agentbench-reproduce.sh --arm model-b --preregistration prereg.json --repeats 3 --out runs/model-b \
    --daemon-config <second config> --daemon-binary <second binary>
```

**Prices.** A model whose name (as the endpoint reports it, provider prefix
included) is not in the bench daemon's `pricing.yaml` is priced at the
table's default rate. The script finds that table beside the bench config
(`VORNIK_BENCH_PRICING` overrides) and the journal records which models it
does not list, so the report says which costs are not list prices. Add your
models to `pricing.yaml` before the run.

`--task-batch` journals each batch of tasks separately, `--repeat-batch`
splits repeats, and `--budget-tokens` caps what a pass may spend against a
prepaid provider. The script's header lists every option.

## 5. Read the result

An arm is a directory of batch journals. Every reader takes them:

```bash
vornikctl bench agent report  <journal>                  # one batch's scoreboard
vornikctl bench agent rollup  runs/model-a              # one arm: cost, efficiency, accuracy
vornikctl bench agent compare runs/model-a runs/model-b # the difference, or a refusal
```

`compare` merges each directory's journals and refuses two arms that differ
in more than the axis you pre-registered: a refusal says the runs measured
different things. It also prints each arm's agent model limits, prices, role
caps and the hidden-test result. `acceptance_pass_rate` is the share of task
runs that pass the hidden tests; `task_success_rate` is the share the
workflow finished.

In `rollup`, *attempted* and *task success* count execution records, not
tasks: a task whose workflow retried has more than one record. The
`acceptance` line counts task runs. The power check sizes the merged run by
its own tasks.

## What a comparison does not tell you

- It measures these tasks, with this harness, on your machine and your
  endpoints; latency is the endpoint's as much as the model's.
- A task set published before a model was trained may be in its training
  data. Prefer the newest set, and check the cut date `report` prints.
- An under-sized comparison is inconclusive, not "no difference": the
  report gives the difference the run could resolve.
