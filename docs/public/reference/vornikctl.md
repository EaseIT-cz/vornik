<!-- Generated from source — do not edit by hand. -->

# vornikctl CLI reference

vornikctl inspects and controls a running vornik daemon.

## vornikctl agent

Connect an AI assistant (Hermes, Claude, Codex) to Vornik

## vornikctl agent connect

Let an AI assistant set up and use Vornik, with you approving on your phone

Connect an assistant to Vornik as an administering agent. It can then create
projects, workflows and connections to your services in its own namespace,
and run them; every credential and every widening of its reach is approved
by you on your phone, and the assistant never sees a credential.

Connect checks the daemon, mints the namespace's agent key (needs a paired
phone: vornikctl pair-device), stores the key in a file only you can read,
and adds one MCP server entry to the assistant's own config. That entry runs
'vornikctl agent mcp-bridge'; the assistant's config never holds the key.

For an assistant that can run shell commands (Claude Code, Codex), connect
also checks that Vornik runs as a different OS user than you: otherwise the
assistant's shell could read Vornik's files, and connect refuses unless you
pass --accept-shared-user.

For any other assistant, 'connect generic --print' mints the key the same
way, writes no assistant config, and prints the MCP entry to paste (the
stdio entry that runs the bridge, and the streamable-HTTP form). --client
names the assistant's kind (default generic); an assistant Vornik has no
adapter for is treated as one that can run shell commands.

```
vornikctl agent connect <hermes|claude-desktop|claude-code|codex|generic> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--accept-shared-user` | `false` | Connect a shell-capable assistant although Vornik's files may be readable to it (see the printed table) |
| `--api-key-stdin` | `false` | Read the operator's admin key from the first line of standard input (pipe it; a terminal is refused), instead of VORNIK_API_KEY or the stored sign-in |
| `--client` |  | generic only: the assistant's client kind, lowercase letters, digits and dashes (default generic) |
| `--dry-run` | `false` | Check and print what would be done, change nothing |
| `--namespace` |  | The agent namespace: 2 to 16 lowercase letters and digits (default: the harness name without dashes, e.g. claudecode) |
| `--print` | `false` | generic only: write no assistant config; print the MCP entry (JSON on standard output) to paste |
| `--url` |  | Vornik's URL (default $VORNIK_API_URL, then http://localhost:8080) |
| `--vornikctl` |  | Absolute path of the vornikctl the assistant runs; symlinks are resolved and the resolved file is recorded (default: this vornikctl). It must be executable by you |

## vornikctl agent disconnect

Revoke an assistant's Vornik key and remove what connect wrote

Revoke the namespace's agent key, remove the MCP server entry connect added to
the assistant's config, and delete the key file. The namespace's projects and
approvals stay, so connecting again resumes where it left off.

```
vornikctl agent disconnect <namespace> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--url` |  | Vornik's URL (default $VORNIK_API_URL, then http://localhost:8080) |

## vornikctl agent host-approval

Ask the paired phone to answer an assistant's own safety prompt (run by the assistant, not by you)

Read an approval request from the assistant (Hermes) on stdin, file it with
Vornik under the namespace's key, wait for the paired phone's answer until
--deadline (unix seconds), and print {"choice": "once"|"session"|"deny",
"reason": ...} on stdout.

An answer from the phone exits 0. Anything else (Vornik unreachable, too
many requests, the deadline passed) prints "deny" with the reason and exits
non-zero. The key is never printed.

```
vornikctl agent host-approval [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--deadline` | `0` | Unix time (seconds) after which the answer is deny (required) |
| `--namespace` |  | The agent namespace whose key to use (required) |
| `--url` |  | Vornik's URL (default $VORNIK_API_URL, then http://localhost:8080) |

## vornikctl agent mcp-bridge

Relay MCP over stdio to Vornik (run by the assistant, not by you)

Relay newline-delimited MCP JSON-RPC between stdin/stdout and Vornik's
companion endpoint, authenticated with the namespace's key file
(<config dir>/vornik/agents/<namespace>.key, written by vornikctl agent connect).

The assistant runs this command from its MCP server entry. stdout carries the
protocol only; diagnostics go to stderr and never include the key.

```
vornikctl agent mcp-bridge [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--namespace` |  | The agent namespace whose key to use (required) |
| `--url` |  | Vornik's URL (default $VORNIK_API_URL, then http://localhost:8080) |

## vornikctl backup

Create a one-file archive of the vornik deployment

Create a tarball containing:
  - pg_dump of the database
  - the artifacts directory
  - the project workspaces directory (per-project git repos)
  - a snapshot of the main config file + configs/ directory

It does not contain the secrets/ directory. For a restore on another host
add --restorable: without the key in secrets/ the stored credentials do not
open there.

Output path defaults to ./vornik-backup-YYYYMMDD-HHMMSS.tgz. The archive
appears there only when it is complete.

Requires: PostgreSQL (not SQLite), and pg_dump on PATH with credentials resolved from config.
The pg_dump major version must be at least the PostgreSQL server major version.

Examples:
  vornikctl backup
  vornikctl backup --out /backups/daily.tgz


```
vornikctl backup [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--export` | `false` | the owner export: no secrets/, the config redacted, and the rows of every secret-material table (keys, tokens, sessions) left out of the dump; restores to an instance whose secrets are set up again |
| `--out` |  | output archive path (default auto-generated) |
| `--restorable` | `false` | also include the secrets/ directory beside the config file (the secret store's key, the env files), so the archive restores on another host; the archive is then as sensitive as those secrets |
| `--scheduled` | `false` | what the installer's daily timer runs: a restorable vornik-scheduled-<UTC>.tgz in retention.backup_dir, checked before it is kept; the oldest beyond retention.backup_keep are pruned, and only vornik-scheduled-* archives ever are |

## vornikctl bench

Benchmark subsystems against labelled datasets

## vornikctl bench agent

Score agent decision quality: tool grants, schema following, tool use

Score the decisions Vornik's control logic makes.

Three probes, reported as vectors and never blended into one score:
  tool-grant       did the lead grant what the task demonstrably needed
  schema-following did each role produce output matching its schema
  tool-use         did the agent call real tools with valid arguments

schema-following and tool-use need no gold set — their ground truth is
configuration, not a recording — so they can gate before any gold pass.

| Flag | Default | Description |
|---|---|---|
| `--include-warmup` | `false` | read a learning study's warm-up journal (refused by default: a warm-up pass is not scored) |

## vornikctl bench agent autopilot

Run the blackbox arm's auto mode once: trigger, generate, replay-trial, promote

Reads the warm-up journals in --run-dir, finds each workflow whose failure
rate since its last trigger is at or above bench.learning.trigger.threshold
(with at least min_samples runs), and runs an operator's three steps for it
through the bench daemon's admin routes: create a bench trigger, generate a
candidate, replay-trial it on the failed executions, and promote it when the
trial passed. Needs VORNIK_API_URL (the bench daemon) and VORNIK_API_KEY (its
admin key). Stops when learning is frozen. Journals every step to
<run-dir>/autopilot.json.

```
vornikctl bench agent autopilot [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--daemon-config` |  | the bench daemon's config, for bench.learning.trigger |
| `--project` | `agentbench` | the benchmark project |
| `--run-dir` |  | the arm's run directory (warm-up journals, autopilot.json) |
| `--tasks` |  | the warm-up task set, for each task's workflow |
| `--trial-wait` | `45m0s` | how long to wait for one replay trial's verdict |

## vornikctl bench agent bare

Run the bare-model baseline on a task set's seeded items

Runs the arm's model alone on every task that has a seed (a borrowed
exercise's stubs) and grades each reply with the task's hidden acceptance
suite, inside the agent image without network, exactly as a swarm arm is
graded.

  --mode bare-pass1    one call, no test feedback (the comparison with the
                       swarm, which never sees the tests either)
  --mode bare-pass2    a second call shown the grader's output after a model
                       failure (Aider's protocol)
  --mode bare-matched  independent calls until --matched-tokens (the swarm
                       arm's median tokens per item) is spent; solved if any
                       passes

The journal records scaffold=<mode>, so bench agent compare refuses to set it
against a swarm journal. The endpoint and model default to
VORNIK_BENCH_MODEL_ENDPOINT and VORNIK_BENCH_MODEL; the key is read from
VORNIK_BENCH_MODEL_API_KEY.

```
vornikctl bench agent bare [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--acceptance-image` |  | agent image the hidden suites run in |
| `--arm` |  | arm name (required) |
| `--endpoint` |  | OpenAI-compatible endpoint (…/v1) |
| `--journal` | `bare-journal.json` | where to write the journal |
| `--matched-tokens` | `0` | bare-matched: the swarm arm's median tokens per item |
| `--mode` | `bare-pass1` | bare-pass1, bare-pass2 or bare-matched |
| `--model` |  | model ID to send |
| `--repeats` | `3` | runs per task |
| `--run-id` |  | identifier for this run |
| `--tasks` |  | task set (only tasks with a seed and a suite run) |

## vornikctl bench agent calibrate

Build a task calibration artifact from a repeated journal

Several journals are merged before the artifact is derived, which is the form a long pass takes: one journal per repeat chunk and task batch, so a 10-repeat 10-task calibration leaves 50 files. The merge refuses inputs that are not one run — a differing arm, pre-registration, or tier policy — and refuses a repeat index that collided across chunks. The pass must have been pre-registered with "kind": "calibration" (one arm, no sigma), and its pre-registration must be unedited since the run.

```
vornikctl bench agent calibrate <journal>... [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--out` | `calibration.json` | where to write the immutable calibration artifact |

## vornikctl bench agent compare

Diff two runs, refusing incomparable arms

Each argument is one journal, or a directory of one arm's batch journals,
which are merged first (refusing batches of different arms). A journal that
records a pinned model is refused when a role was served another model.

```
vornikctl bench agent compare <journal-or-dir-a> <journal-or-dir-b> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | emit JSON instead of a table |

## vornikctl bench agent comparison-preregistration

Write the pre-registration for a two-model comparison

Writes a comparison pre-registration for two arms that differ only in their
model: metric acceptance_pass_rate, axis models, the pairs needed for
--target-delta. Without --sigma-d and --sigma-n it inherits the noise of the
v10 calibration on the v3 measured set and says so in its rationale.

```
vornikctl bench agent comparison-preregistration [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--arms` | `[]` | the two arm names, comma-separated |
| `--out` | `prereg.json` | where to write it |
| `--repeats` | `1` | runs per task in each arm |
| `--sigma-d` | `0` | your measured paired noise (0: inherit, see help) |
| `--sigma-n` | `0` | the pairs sigma-d was measured over |
| `--target-delta` | `0.1` | the difference in pass rate worth detecting |
| `--tasks` |  | the task set the arms run |

## vornikctl bench agent decider-labels

Grade every candidate of an attempts arm with its task's hidden suite (arm E labels)

Benchmark design §12.54.2. For each task run in the journals, reads its
decision rounds from the bench database (VORNIK_BENCH_DSN), rebuilds each
round's base tree (from --workspace by commit, or, when the workspace's
reset has replaced that history, by running the same reset on a scratch
repository), applies each attempt's
candidate patch and grades it with the task's hidden suite (--tasks,
--acceptance-image), then writes one JSON line per candidate to --out.
Labels: pass, fail, not_compiled, not_applied, harness_error.

```
vornikctl bench agent decider-labels <journal-or-dir>... [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--acceptance-image` |  | the grader image the measured runs used |
| `--out` |  | the labels file to write (JSON lines) |
| `--tasks` |  | the task set the arm ran (its hidden suites grade the candidates) |
| `--workspace` |  | the bench workspace repository the arm ran in |

## vornikctl bench agent freeze

Freeze learning before the measured pass and record the learned state

```
vornikctl bench agent freeze [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--run-dir` |  | the arm's run directory |

## vornikctl bench agent gate

Evaluate the pre-registered agent benchmark release gate

```
vornikctl bench agent gate <baseline-journal> <candidate-journal> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--calibration` |  | calibration artifact (required) |
| `--json` | `false` | emit the complete decision as JSON |
| `--noise-floor` |  | noise-floor artifact (required) |
| `--policy` |  | release gate policy (required) |

## vornikctl bench agent gold

Record ground truth from an unrestricted-ceiling arm

Record ground truth by running the task set with no grant ceiling and
keeping the tools each PASSING run actually invoked.

Refuses when the task set is unchanged: regenerating against the same set
replaces the ground truth the gate measures against, which makes prior
numbers incomparable and future ones unfalsifiable. To rebuild anyway,
delete the pinned manifest — that is a reviewable diff.

```
vornikctl bench agent gold [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--benchmark-project` |  | the only project this deployment permits benchmarking in |
| `--database` |  | target database |
| `--gold` | `gold.json` | pinned gold manifest to write, and to fence against if it exists |
| `--i-know-this-wipes` |  | must equal --database; this run bulk-writes and clears it |
| `--project` |  | project to run in |
| `--runs` | `3` | unrestricted-ceiling runs per task; a task no run passes is excluded |
| `--swarm` |  | swarm whose roles execute the tasks |
| `--task-set-hash` |  | digest of the task set being recorded; the regeneration fence compares against it |
| `--tasks` |  | JSON task set to run |
| `--workspace` |  | the benchmark project's git workspace; each task's declared targets are cleared from it before the task runs, so it starts from a pristine tree (benchmark LLD §12.23) |

## vornikctl bench agent gold-merge

Combine per-batch gold manifests into one pinned set

Combine per-batch gold manifests into one.

A full gold pass is hours long; losing it to a dropped session means
re-spending all of it. Running in batches caps that loss to one batch —
this is what makes the partials usable afterwards.

Paths accumulate across batches. An exclusion survives only if NO batch
recorded a path, because a task that passed once was measurable.

```
vornikctl bench agent gold-merge <batch.json>... [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--out` | `gold.json` | where to write the merged manifest |

## vornikctl bench agent learn

Tick the bench daemon's instinct worker every N completed warm-up runs

Counts the completed warm-up runs in --run-dir's journals and, when --every
more have completed since the last tick, asks the bench daemon for one
instinct tick (POST /api/v1/admin/bench/instinct-tick). --every must equal
the daemon's bench.learning.instinct_every. Journals an intent before the
call and the result after in <run-dir>/learn.json; an intent left without a
result by a crash is ticked again at its run count. Stops at the freeze.
Needs VORNIK_API_URL (the bench daemon) and VORNIK_API_KEY (its admin key).

```
vornikctl bench agent learn [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--every` | `0` | completed warm-up runs per tick; must equal bench.learning.instinct_every |
| `--run-dir` |  | the arm's warm-up run directory (journals, learn.json) |

## vornikctl bench agent learned-state

Record the learned state; with --verify, fail if it moved since the freeze

```
vornikctl bench agent learned-state [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--check-phase` |  | warmup or measure: refuse a pass whose phase does not match the freeze; reads --daemon-config, writes nothing |
| `--daemon-config` |  | the bench daemon's config, for the arm's learning switches (with --check-phase) |
| `--promoted-files` | `false` | print each promoted workflow and the SHA-256 of its latest promoted file, for preflight check 3c; writes nothing |
| `--run-dir` |  | the arm's run directory |
| `--verify` | `false` | fail if the learned state moved since the freeze |

## vornikctl bench agent noise-floor

Measure paired release-gate noise from two same-config arms

Both journals must come from passes pre-registered with "kind": "noise_floor" (one arm, no sigma — the pass exists to measure it), with pre-registrations unedited since the run.

```
vornikctl bench agent noise-floor <same-config-journal-a> <same-config-journal-b> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--out` | `noise-floor.json` | where to write the immutable noise-floor artifact |

## vornikctl bench agent pilot-check

Judge a learning arm's pilot against the pre-registered learning floor

Reads the arm's measured journals in name order (warm-up journals skipped)
and judges the first learningGate.pilotRuns runs whose learning acts were
examined. An unexamined run is skipped, never read as zero.

Exit codes (a study driver branches on these, never on the text):
  0  not yet: fewer examined runs than the pilot needs
  1  usage error
  2  journal read error
  3  below the floor: stop the arm
  4  not examined: more runs skipped than the pilot size; stop the arm
  5  passed: stop running the check

```
vornikctl bench agent pilot-check <journal-or-dir>... [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--arm` |  | the learning arm to judge |
| `--preregistration` |  | the study's pre-registration (with a learningGate) |

## vornikctl bench agent pin-swarm

Pin every role of a swarm file to one model, or restore the original

Writes the swarm file with every role's model set to --model and its
modelFallback and modelTier removed, so a comparison arm runs exactly one
model. The original is kept at --keep; --restore writes it back.

It is stateless: it refuses a swarm file that is neither the kept original
nor the pin it would write, so a hand edit or another arm's pin is never
overwritten. It prints the pinned file's sha256.

```
vornikctl bench agent pin-swarm [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--keep` |  | where the original is kept (required) |
| `--min-role-max-tokens` | `0` | raise every role's maxTokens below this to it, in the same pin (a reasoning model's room) |
| `--model` |  | the model every role is pinned to |
| `--restore` | `false` | write the kept original back and remove it |
| `--swarm-file` |  | the bench swarm file to pin (required) |

## vornikctl bench agent probe-model

Check that an OpenAI-compatible endpoint lists and serves a model

GET <endpoint>/models must list --model, and one short completion must
answer under that id: a router that lists a model it cannot serve now
fails here, before a comparison arm spends hours on it. The key is read
from VORNIK_BENCH_MODEL_API_KEY, as bench agent bare reads it.

```
vornikctl bench agent probe-model [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--endpoint` |  | OpenAI-compatible endpoint (…/v1) |
| `--model` |  | the model id to probe |

## vornikctl bench agent release-preregistration

Derive the shared release pre-registration from reviewed gate artifacts

```
vornikctl bench agent release-preregistration [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--arms` | `[]` | baseline and candidate arm names (required) |
| `--calibration` |  | calibration artifact (required) |
| `--noise-floor` |  | noise-floor artifact (required) |
| `--out` | `release-preregistration.json` | where to write the shared pre-registration |
| `--policy` |  | release gate policy (required) |
| `--rationale` |  | why this release comparison is being run (required) |

## vornikctl bench agent report

Print a run's scoreboard

```
vornikctl bench agent report <journal> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | emit JSON instead of a table |

## vornikctl bench agent reproduction

Draw a checked submission's reproduction sample, or compare a reproduction with it

## vornikctl bench agent reproduction compare

Compare a reproduction's journals with a checked submission on its sample; writes <results>/reproductions/<login>-<date>.json

```
vornikctl bench agent reproduction compare <submission-dir> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--compared-by` |  | who ran the comparison: a maintainer's GitHub login, or ci (required) |
| `--journals` | `[]` | the reproduction's journal files (required) |
| `--reproducer` |  | the GitHub login that opened the reproduction's pull request (required) |
| `--results` |  | the submission's results directory in this repo (required) |

## vornikctl bench agent reproduction draw

Draw the reproduction sample of a checked submission (seed from crypto/rand) into <results>/reproduction.json

```
vornikctl bench agent reproduction draw <submission-dir> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--drawn-by` |  | who drew it: a maintainer's GitHub login, or ci (required) |
| `--results` |  | the submission's results directory in this repo (required) |
| `--tasks` |  | the published task set the submission ran (required) |

## vornikctl bench agent rescore

Re-score a completed journal under the current contract, without re-running

Re-score a completed journal under the CURRENT scoring contract.

Bumping HarnessVersion correctly makes every earlier figure incomparable,
and until this existed the only way back was to re-run the pass — hours of
wall clock and, on a prepaid allowance, days of waiting for a quota reset.
The evidence a probe reads is already in the ledger, so this re-scores the
evidence instead of re-buying it. No agent runs.

Cost, tokens, success and every arm axis describing the RUN are preserved:
re-scoring changes what a number MEANS, not what happened.

```
vornikctl bench agent rescore <journal> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--database` |  | the benchmark database to READ traces from |
| `--gold` |  | gold manifest the grant probe scores against |
| `--out` |  | where to write the re-scored journal (required) |
| `--tasks` |  | the task set whose scoring policies the journal's TASK SCORES were computed under. Required when the journal carries task scores: a score's policy (producer step, verifier step, kind) lives in the task spec, not in the journal, so without it the release metric could only be copied forward unverified under a new harness stamp |

## vornikctl bench agent results-table

Print the results table of every submission under a root, with results from --results, or write it into a page between its markers

```
vornikctl bench agent results-table <submissions-root> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--into` |  | write the table into this page between <!-- submissions:start --> and <!-- submissions:end --> |
| `--results` |  | the root of the results directories in this repo, one per submission (required) |

## vornikctl bench agent rollup

Print the customer figures: cost, efficiency, accuracy, success rate

Print the customer figures for one run, or for several batches of one run.

Several journals are merged before rolling up, and merging REFUSES arms
that disagree — a batched pass is one experiment or it is not a pass.

```
vornikctl bench agent rollup <journal-or-dir>... [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | emit JSON instead of a table |

## vornikctl bench agent run

Run one arm and journal its probe verdicts

```
vornikctl bench agent run [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--acceptance-image` |  | agent image the hidden acceptance suites run in (podman, no network); needed when --workspace is set and a task carries a suite (benchmark LLD §12.24) |
| `--arm` |  | name of the arm being run; must be one the pre-registration declares |
| `--benchmark-project` |  | the only project this deployment permits benchmarking in |
| `--calibration` |  | release calibration artifact pinned by the pre-registration |
| `--context-policy` |  | REQUIRED: names the policy under test (suppression set, advert gating, ceiling). It is the independent variable, so a run that does not name it cannot be compared |
| `--daemon-binary` |  | path to the daemon binary under test; hashed into the arm key so a release change refuses comparison instead of silently producing one |
| `--daemon-config` |  | path to the config the daemon reads; hashed into the arm key |
| `--database` |  | target database |
| `--evidence-dir` |  | write each graded repeat's produced files under <dir>/<task>-r<repeat>/ (the evidence a benchmark submission carries) |
| `--expect-model` |  | the model every role is pinned to: recorded in the journal, and the run fails after writing it when a role was served another model |
| `--gate-policy` |  | release gate policy pinned by the pre-registration |
| `--gold` |  | pinned gold manifest; omit to run only the probes that need none |
| `--i-know-this-is-unreproducible` | `false` | score with a dirty or unstamped harness. The resulting figures cannot be regenerated from any commit and must not be published |
| `--i-know-this-wipes` |  | must equal --database; this run bulk-writes and clears it |
| `--journal` | `journal.json` | where to write the run journal |
| `--noise-floor` |  | release noise-floor artifact pinned by the pre-registration |
| `--phase` |  | "warmup" for a learning study's warm-up pass: journaled, and refused by every scoring reader unless --include-warmup |
| `--pinned-swarm-sha256` |  | the pinned swarm file's sha256 (from bench agent pin-swarm), recorded in the journal |
| `--preregistration` |  | REQUIRED: committed manifest stating the run kind, arms, metric, intended delta and computed n. A comparison (the default) names two or more arms; a calibration or noise_floor pass names one and declares no sigma. --arm must be a declared arm |
| `--pricing` |  | the bench daemon's pricing.yaml: the journal records which observed models it does not list, priced at its default rate |
| `--project` |  | project to run in |
| `--published-task-set` | `false` | deprecated, does nothing: every task set is published, and a gate run records that itself |
| `--repeat-offset` | `0` | shift the repeat index this invocation stamps, so a run split across several invocations produces globally unique (task, repeat) pairs. Pass chunk_index * repeat_batch. Without it every chunk numbers its repeats from 1, and calibration refuses the collision rather than counting one repeat many times |
| `--repeats` | `1` | runs per task; repeats shrink a task's contribution to sigma_d but add no pairs |
| `--role-max-tokens` | `0` | the floor pin-swarm raised role reply caps to: the run records each role's cap from --swarm-file, whose sha256 must equal --pinned-swarm-sha256 |
| `--run-id` |  | identifier for this run |
| `--swarm-file` |  | with --role-max-tokens: the pinned swarm file the daemon runs |
| `--swarm` |  | swarm whose roles execute the tasks |
| `--task-set-full` |  | the WHOLE task set this run is one batch of. The arm's task-derived axes describe this file rather than --tasks, so batches of one arm merge instead of being refused as disagreeing arms. Takes a FILE, never a digest: a hash typed by hand can be wrong in a way nothing detects, a file cannot |
| `--tasks` |  | JSON task set to run |
| `--workspace` |  | the benchmark project's git workspace; each task's declared targets are cleared from it before the task runs, so it starts from a pristine tree (benchmark LLD §12.23) |

## vornikctl bench agent stamp-learning

Write copies of journals with each run's learning acts read from VORNIK_BENCH_DSN

Reads each journal, counts what learning did in each task run's executions
from the bench database (VORNIK_BENCH_DSN), and writes the stamped copy to
--out under the same file name. The originals are evidence and are never
rewritten.

```
vornikctl bench agent stamp-learning <journal-or-dir>... [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--out` |  | directory for the stamped copies |

## vornikctl bench agent stamp-models

Fill a journal's observed models from the bench ledger; scores unchanged

Fill a journal's observed models (manifest.arm.models) from the bench
ledger named by VORNIK_BENCH_DSN, and recompute its arm key.

For journals whose models the run could not stamp, which left the arm key
PARTIAL. Records, verdicts, task scores and harnessBuild are not changed:
the models are what the ledger recorded when the run happened. Writes the
result to --out; the original stays as it is.

```
vornikctl bench agent stamp-models <journal> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--out` |  | write the stamped journal here (required; must differ from the input) |

## vornikctl bench agent taskset-hash

Print a task set's digest, which the gold fence compares against

Print a task set's digest.

This is what --task-set-hash takes and what the regeneration fence compares
against, so it must be computed the same way the harness computes it —
order-independent and length-prefixed, not a sha256 of the file.

```
vornikctl bench agent taskset-hash <tasks.json>
```

## vornikctl bench agent verify-submission

Check a benchmark submission: journals, pre-registration, evidence, and a re-grade of every graded repeat

Checks a submission directory (journals/*.json, prereg.json, evidence/, submission.json)
against the published task set named by --tasks: harness version and build, the agent
image by digest, the published set and the unedited pre-registration, a re-grade of every
graded repeat with the run's own grader, completeness against the pre-registered repeat
count, and the evidence's hashes. Exit 0 checked, 1 refused, 2 not verified (no --pull),
3 unchecked (over --max-bytes or past --timeout).

```
vornikctl bench agent verify-submission <dir> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--max-bytes` | `209715200` | the largest submission checked; above it the verdict is unchecked |
| `--pull` | `false` | pull the agent image by digest and check its id (CI always passes it) |
| `--results` |  | with --write: the submission's results directory in this repo, never the submission itself |
| `--submitter` |  | with --write: the GitHub login that opened the submission's pull request |
| `--tasks` |  | the published task set the submission ran (required) |
| `--timeout` | `4h0m0s` | the longest a verification runs; past it the verdict is unchecked |
| `--verified-by` |  | with --write: who ran this verification (a maintainer's GitHub login, or ci) |
| `--write` | `false` | write verification.json into --results (needs --verified-by and --submitter) |

## vornikctl bench memory

Score memory retrieval quality on a labelled dataset

Score memory retrieval quality on a labelled dataset.

Reports three tiers separately and never blended: judge-free retrieval
metrics (context recall/precision/MRR), judged answer accuracy, and
cost/latency. The judge-free tier is the one cheap enough to gate on.

## vornikctl bench memory aggregate

Summarise repeated runs: mean, spread, and the gate tolerance each metric needs

Summarise repeated runs of the same experiment.

The variance of a metric — not its value — is what decides whether the
metric can be gated at all. A metric identical across every run can carry
an exact-equality gate; one that moves needs a tolerance, reported here as
3 standard deviations.

Refuses to average runs whose comparability keys differ, and refuses any
run already marked untrustworthy.

```
vornikctl bench memory aggregate <run-dir>... [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Print the aggregation as JSON |

## vornikctl bench memory compare

Compare two runs, refusing when they are not comparable

```
vornikctl bench memory compare <run-dir-a> <run-dir-b>
```

## vornikctl bench memory report

Print the scoreboard for a completed run

```
vornikctl bench memory report <run-dir>
```

## vornikctl bench memory run

Run the benchmark and write a manifest, journal and results

```
vornikctl bench memory run [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--accept-unverified-path` | `false` | Permit a --tier2-only run whose retrieval path cannot be shown deterministic: an external service that does not report a retrieval method, or a competitor that reranks internally. REQUIRED for --system external. It does not silence the check — the run is stamped retrieval_path_unverified in its comparability key, so it can never compare clean against a gate baseline that proved determinism |
| `--answer-model` |  | Model that answers from retrieved context |
| `--category` |  | Only run this category |
| `--corpus-dir` |  | Directory of documents forming the haystack for the native dataset. Required with --dataset native, whose gold set names documents in this directory; the longmemeval and locomo datasets carry their own haystacks and ignore it. |
| `--database` |  | Target database name (required) |
| `--dataset-path` |  | Path to the dataset file (or gold set, for native) |
| `--dataset-sha256` |  | Expected dataset digest; verified before the run |
| `--dataset` |  | Dataset: longmemeval \| locomo \| native (required) |
| `--external-bank-delete-path` |  | Route template that DELETES one bank, e.g. '/v1/default/banks/{bank}'. Without it teardown is a no-op and each run re-ingests into the previous run's bank: the corpus accumulates, precision falls run over run, and repeated runs are not comparable. Hindsight measured 0.806 then 0.639 precision on identical items for exactly this reason |
| `--external-config-path` |  | Route reporting the external system's effective config; unset marks the comparability key PARTIAL |
| `--external-dialect` |  | Request-BODY shape for --system external: empty = the conventional guess, 'hindsight' = the shape verified against hindsight 0.9.0 (batched `items[]` ingest keyed `timestamp`, idempotent PUT bank create). Paths stay separately configurable; only bodies and the create method differ |
| `--external-ingest-path` |  | Override the external ingest route (default: a conventional shape) |
| `--external-recall-path` |  | Override the external recall route |
| `--external-token` |  | Bearer token for the external system |
| `--external-url` |  | Base URL of the external system (--system external) |
| `--i-know-this-wipes` |  | Name the database this run will bulk-write (required) |
| `--json` | `false` | Print results as JSON |
| `--judge-model` |  | Model that grades answers |
| `--max-degraded-rate` | `0` | Tighten the untrustworthy threshold below the 20% ceiling (0 = ceiling) |
| `--max-items-per-category` | `0` | Cap items per category (0 = all) |
| `--max-items` | `0` | Cap total items (0 = all) |
| `--max-tokens` | `4096` | Context budget requested from the system |
| `--our-extraction-model` |  | The daemon's OWN ingest/retrieval model (titler, classifier, reranker) for the comparability key. Unset marks the key partial — the companion surface cannot report it, and guessing would misrepresent the run. |
| `--profile` |  | Model profile: local \| judged \| cloud (required unless every model flag is set) |
| `--recall-method` |  | The retrieval path actually EXERCISED, for the comparability key — e.g. context-assembly+rerank \| context-assembly \| interactive. Verify it against the usage ledger, not the config: a reranker can be enabled and correctly wired and still never fire, in which case the flag you requested proves nothing. Unset records the method as unknown rather than assuming one. |
| `--resume` | `false` | Skip items already judged in the run directory's journal |
| `--run-dir` |  | Directory for journal/manifest/results (default: bench-runs/<timestamp>) |
| `--system` | `vornik` | System under test: vornik \| external |
| `--tier2-only` | `false` | Score RETRIEVAL only (context recall/precision/MRR): no answer generation, no judge, no model credentials. Accuracy is reported as undefined, not zero. This is the mode a CI gate uses — the RRF retrieval path is deterministic where judged accuracy has sd ~4.5% at n=30 and would fire on noise. It also stops REQUESTING the reranked path, and REFUSES the run if recall reports a rerank happened anyway or cannot say which path it took: an LLM reranker is billed per call and reorders between identical runs, so it must be off on the deployment under test (memory.reranker.enabled: false) — this flag alone cannot disable it |

## vornikctl bench memory verify-determinism

Require two runs of the same fixture to have retrieved byte-identically

Compare the per-question retrieval of two runs and fail on any difference.

This is the blocking half of the retrieval CI gate. It needs no committed
baseline, so it can never go stale: there is nothing to re-bless when
retrieval legitimately improves.

It compares the CHUNK-LEVEL RANK ORDER, not the metrics. On 2026-08-11 RRF
ties broke arbitrarily and two identical runs ranked differently, while every
metric said they matched — tier-2 collapses chunks to documents and the
document set was unchanged. A metrics-based check is blind to the defect this
exists to catch.

Intended use: run the fixture twice with --tier2-only, then verify.

```
vornikctl bench memory verify-determinism <run-dir-a> <run-dir-b>
```

## vornikctl companion

Manage vornik-companion plugin sessions (LLD 21)

Mint and list per-session bearer keys for host-LLM clients
(Claude Code today; Codex / Gemini CLI / opencode tomorrow).

A companion key is bound to ONE project, optionally narrowed to a
workflow allowlist and a USD budget cap. The host plugin presents the
key as a normal sk-vornik-* bearer; the daemon's auth layer reads the
scope columns on every call.

Revocation: use 'vornikctl key revoke <id> --project=X'. There is no
separate companion-revoke — the underlying api_keys row revokes the
same way regardless of how it was minted.

## vornikctl companion connect

Connect Claude Desktop (and Cowork), Cursor, opencode, or any other assistant, to Vornik with a companion key

Check a companion key against Vornik, then store it in a file only you can
read. For claude-desktop, also add one MCP server entry to Claude Desktop's
config that runs 'vornikctl companion mcp-bridge'. The Claude config never
holds the key.

For cursor, also install the Vornik plugin (MCP entry, an always-applied
rule, skills) into ~/.cursor/plugins/local/vornik-companion; its MCP entry
runs this binary's bridge, so no Cursor config holds the key. It refuses a
key with no default repo scope unless --allow-unscoped. Reload the Cursor
window after.

For opencode, also add a stdio entry that runs the bridge to opencode.json,
and install a plugin that adds Vornik's working rules and a session digest
to the system prompt, plus the companion skills (as skills/vornik-*), into
opencode's config directory ($XDG_CONFIG_HOME/opencode). A commented
opencode.json, or a plugin file that is not Vornik's, is refused before
anything is written. It refuses an unscoped key unless --allow-unscoped.

For any other assistant (Gemini CLI, ...), 'connect generic --print'
writes no assistant config. It prints the MCP entry to paste: a stdio form
that runs the bridge, and a streamable-HTTP form that reads the key from an
environment variable. It warns when the key has no default repo scope. The
key is never printed.

The key comes from --key-stdin, else VORNIK_COMPANION_TOKEN. connect does not
mint keys: an operator mints one with 'vornikctl companion grant'. An
agent-admin key is refused (use 'vornikctl agent connect').

Claude Code and Codex use their companion plugins instead.

```
vornikctl companion connect <claude-desktop|cursor|opencode|generic> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--allow-unscoped` | `false` | cursor and opencode only: accept a key with no default repo scope (its notes are stored unscoped) |
| `--key-stdin` | `false` | Read the companion key from standard input (piped) |
| `--name` | `default` | The companion key's name (2 to 16 lowercase letters and digits) |
| `--print` | `false` | generic only: write no assistant config; print the MCP entry to paste |
| `--url` |  | Vornik's URL (default $VORNIK_URL, then $VORNIK_API_URL, then http://localhost:8080) |

Example:

```
printf '%s\n' "$VORNIK_COMPANION_TOKEN" | vornikctl companion connect claude-desktop --key-stdin --url https://vornik.example
```

## vornikctl companion disconnect

Remove the companion entry from Claude Desktop (if any) and delete its key file

Remove what 'vornikctl companion connect' wrote. It revokes nothing on the daemon: the key belongs to the operator who minted it ('vornikctl companion keys').

```
vornikctl companion disconnect <claude-desktop|cursor|opencode|generic> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--name` | `default` | The companion key's name (2 to 16 lowercase letters and digits) |

## vornikctl companion doctor

Check a companion connection and print the fix for each failure

Check the key file, the daemon and the key itself, one line per check, each
failure with its fix; for claude-desktop, also the Claude Desktop entry. With
--client generic it also names the key the bridge uses and what it cannot see
(your assistant's own entry and environment). It changes nothing. Exit status
0 when every check passes, 1 otherwise.

```
vornikctl companion doctor [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--client` | `claude-desktop` | The client to check |
| `--name` | `default` | The companion key's name (2 to 16 lowercase letters and digits) |
| `--url` |  | Vornik's URL (default $VORNIK_URL, then $VORNIK_API_URL, then http://localhost:8080) |

## vornikctl companion grant

Mint a new companion key (raw secret shown ONCE)

Mint a per-session bearer key for a companion project. The raw
secret is printed exactly once — capture it and feed it to your host
LLM client's plugin store. The daemon stores only the sha256 hash.

```
vornikctl companion grant [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--budget-usd` |  | Lifetime USD budget cap for this key (omit for uncapped) |
| `--client` |  | Host LLM client: claude-code \| codex \| hermes \| openclaw \| claude-desktop \| gemini-cli \| opencode, or any other lowercase name (letters, digits, dashes; 2 to 32) for an assistant with no adapter (required) |
| `--expires` |  | Expiration (RFC3339 or duration like 30d, 6m). Empty = never expires. |
| `--json` | `false` | Emit JSON instead of human text |
| `--label` |  | Operator-friendly session label (e.g. 'vadim/laptop') |
| `--memory-all` | `false` | Shorthand for --memory-read --memory-write. |
| `--memory-read` | `false` | Allow this key to call recall() against the project's RAG store. |
| `--memory-write` | `false` | Allow this key to call remember() to deposit notes into the project's RAG store. Implies --memory-read. |
| `--no-delegate` | `false` | Refuse every task tool (delegate/status/result/cancel/list/catalog) for this key — the shape of a front agent's memory key |
| `--oidc-only` | `false` | Do not print the secret: the key is used only through a GitHub Actions trust (vornikctl companion trust-github) |
| `--remember-ttl-days` | `0` | Days a note saved with remember lasts when the call passes no ttl_days (0: the class default, 30 days for a note; at most 3650) |
| `--repo-scope` |  | Default repo_scope stamped on memory calls that omit it (e.g. github.com/ORG/REPO). Recommended for clients without a SessionStart scope injector (Codex) so deposits can't land NULL-scoped. An explicit per-call repo_scope still overrides it. |
| `--skill-admin` | `false` | Allow this key to approve/reject skills (the human gate that promotes a draft to active). |
| `--skill-all` | `false` | Shorthand for --skill-read --skill-write --skill-admin. |
| `--skill-read` | `false` | Allow this key to call skill_search/get/list on the knowledge-skill store. |
| `--skill-write` | `false` | Allow this key to call skill_propose (draft a skill). Implies --skill-read. |
| `--tools` |  | Offer this key only these tools, comma-separated (e.g. recall,remember); each must be one its other settings allow |
| `--workflows` |  | Comma-separated workflow allowlist (omit for 'all project workflows') |
| `-p`, `--project` |  | Project ID (required) — typically companion-<user> |

## vornikctl companion hints

List the companion hints for a project: state, follow rate, last client contact

List each companion hint for a project: whether it is active, muted,
inactive (shipped muted), backed off or off, its last 10 firings and follow
rate, and when each companion key last fetched the catalogue and uploaded
outcomes. Mute a hint or turn hints off in the project's companion block.

```
vornikctl companion hints [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit the report as JSON |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl companion instructions

Print how an assistant should work with Vornik, for its AGENTS.md (or write it there)

Print the working rules Vornik's companion endpoint sends every session,
read from the daemon with your companion key, preceded by what an assistant
without Vornik hooks needs: call recent_memory when a session starts, and
find Vornik's tools under the prefix your assistant gives them.

--write <file> puts the text between <!-- vornik:start --> and
<!-- vornik:end -->, replacing an earlier copy and keeping the rest of the
file. A missing file is created; a file with unbalanced markers is refused.

The key comes from VORNIK_COMPANION_TOKEN, else the key file connect wrote.

```
vornikctl companion instructions [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--name` | `default` | The companion key's name (2 to 16 lowercase letters and digits) |
| `--url` |  | Vornik's URL (default $VORNIK_URL, then $VORNIK_API_URL, then http://localhost:8080) |
| `--write` |  | Write the text into this file between the vornik markers |

## vornikctl companion keys

List companion keys for a project (no secrets shown)

```
vornikctl companion keys [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON instead of a table |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl companion login

Sign this machine in to Vornik through the browser (no key to copy)

Sign this machine in to Vornik's companion endpoint with the OAuth device
grant: vornikctl prints an address and a short code, you open the address in
any browser, sign in and approve, and the tokens land in the key file the
bridge reads (<config dir>/vornik/companion/<name>.key, mode 0600).

The key file refreshes itself: the bridge and 'vornikctl companion token'
take a lock on it, reuse the access token while it lasts, and refresh it
otherwise. A file that holds a companion key is not replaced unless you pass
--force, since automation may depend on it.

Vornik must have companion.oauth enabled with a public_url.

```
vornikctl companion login [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--force` | `false` | Replace a companion key held in the key file |
| `--name` | `default` | The key file's name (2 to 16 lowercase letters and digits) |
| `--url` |  | Vornik's URL (default $VORNIK_URL, then $VORNIK_API_URL, then http://localhost:8080) |

## vornikctl companion mcp-bridge

Relay MCP over stdio to Vornik with a companion key (run by the assistant, not by you)

Relay newline-delimited MCP JSON-RPC between stdin/stdout and Vornik's
companion endpoint, authenticated with the companion key file
(<config dir>/vornik/companion/<name>.key, written by vornikctl companion connect).
VORNIK_COMPANION_TOKEN, when set, is used instead of the file (a manual run).

Claude Desktop runs this command from its MCP server entry. stdout carries the
protocol only; diagnostics go to stderr and never include the key.

```
vornikctl companion mcp-bridge [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--name` | `default` | The companion key's name (2 to 16 lowercase letters and digits) |
| `--url` |  | Vornik's URL (default $VORNIK_URL, then $VORNIK_API_URL, then http://localhost:8080) |

## vornikctl companion oauth

List and revoke the apps connected to a project's companion keys over OAuth

## vornikctl companion oauth list

List the OAuth-connected apps of a project's companion keys

List each app connected over OAuth to a companion key of the project: the
app's client id and the name it gave itself, the key's prefix and label, and
the app's last use. No token is shown. With a companion key, only that key's
apps are listed.

```
vornikctl companion oauth list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON instead of a table |
| `--key` |  | Only this companion key: its id, or a prefix that matches one key |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl companion oauth revoke

Disconnect one app from one companion key, keeping the key

Revoke every token one OAuth-connected app holds for one companion key.
The key and its other apps keep working; revoke the key itself to end every
app's access.

```
vornikctl companion oauth revoke [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--client` |  | The app's client id, as list shows it (required) |
| `--key` |  | The companion key: its id, or a prefix that matches one key (required) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl companion token

Print a current companion bearer token for scripts (refreshed when needed)

Print what to present as the companion bearer: for a signed-in machine a
current access token (refreshed under the key file's lock when a minute or
less remains), for a key file the key itself. The token goes to stdout; treat
it as a secret.

```
vornikctl companion token [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--header-json` | `false` | Print {"Authorization": "Bearer <token>"}, the form Claude Code's headersHelper reads |
| `--name` | `default` | The key file's name (2 to 16 lowercase letters and digits) |

## vornikctl companion trust-github

Bind a companion key to one GitHub Actions workflow (the job needs no stored secret)

Bind a companion key to one workflow file on one branch of one repository.
A job of that workflow then authenticates with the ID token GitHub issues to
its run (permissions: id-token: write), requested for --audience. Every claim
must match exactly; the key's project, workflows, budget and limit apply.

--repo-id is the repository's numeric id, which survives a rename:
  gh api repos/<owner>/<name> --jq .id

```
vornikctl companion trust-github [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--audience` |  | Token audience the job requests (default: this Vornik's URL) |
| `--event` |  | Comma-separated events (default push,schedule,workflow_dispatch; pull_request is refused) |
| `--key` |  | Companion key id (required) |
| `--ref` | `refs/heads/main` | Branch or tag ref the workflow runs on |
| `--repo-id` | `0` | The repository's numeric id (required) |
| `--repo` |  | Repository, owner/name (required) |
| `--workflow` |  | Workflow file, .github/workflows/<file>.yml (required) |
| `-p`, `--project` |  | The key's project (required) |

## vornikctl companion trusts

List a project's GitHub Actions trusts, with when each last served a request

```
vornikctl companion trusts [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl companion untrust

Remove a GitHub Actions trust

```
vornikctl companion untrust <trust id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-p`, `--project` |  | Project ID (required) |

## vornikctl config

Inspect and control daemon configuration

## vornikctl config keys

List the project config keys this binary accepts, and which release introduced each

Print every project config key THIS BINARY accepts.

This answers two different upgrade questions, and they are not the same:

  "would my config load under this binary?"  — the full list, always correct,
      because it is derived from the schema rather than maintained by hand.

  "what is new since the release I am running?" — pass --since <release>. Keys
      that predate per-key provenance are reported as older than tracking
      rather than guessed at.

A key your config uses that is NOT in this list is why a project went dark:
deploy the binary that knows the key first, then the config.

```
vornikctl config keys [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | JSON output instead of the table |
| `--since` |  | Only keys introduced after this release (e.g. 2026.9.4) |

## vornikctl config mcp-server-ensure

Add a daemon-wide MCP server to config.yaml unless one with that name exists

Add a daemon-wide MCP server entry (mcp.servers) to config.yaml when no
entry with the same name exists. An existing entry is left exactly as it is.
The daemon reads the change at its next reload or restart. A project still
reaches the server only through its own mcp.servers subscription.

```
vornikctl config mcp-server-ensure [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--bearer-secret` |  | name of the secret the daemon sends as the bearer token, for example SCRAPER_AUTH_TOKEN (the name, never the value) |
| `--config` |  | config.yaml to edit (default: the one the daemon reads) |
| `--name` |  | server name |
| `--timeout-seconds` | `0` | per-request timeout (0: the daemon's default) |
| `--transport` |  | transport: sse, http or stdio |
| `--url` |  | server URL |

## vornikctl config reload

Trigger a configuration reload

Trigger a manual reload of the daemon config and registry. Equivalent
to sending SIGHUP to the vornik process. Useful when the file watcher
doesn't pick up a change (network filesystem, edit-in-place with
overwrite semantics, etc).

```
vornikctl config reload [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--force` | `false` | Reload even when validation errors are present |

## vornikctl config reload-status

Show last reload outcome and any validation errors

```
vornikctl config reload-status [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | JSON output instead of the human summary |

## vornikctl config show

Dump effective daemon config (secrets redacted)

Print the configuration the running daemon resolved, secrets redacted.

The dump follows a hot reload. With --provenance every key is printed with
where its value came from — file, env, placeholder, alias, default, derived,
secret_file, or unset (the zero value; nothing set it, which is how a key
written to a tree the daemon never reads looks). An origin of env_invalid
names a variable that was set and did not parse.

```
vornikctl config show [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `true` | JSON output (default; --json=false with --provenance prints a table) |
| `--provenance` | `false` | Print every key with the origin and source of its value |
| `--trees` | `false` | Add the registry trees: which file supplied each project, swarm, workflow and role, and the files the loader refused |

## vornikctl control-plane

Control-plane proposal ledger (troubleshooting / config proposals)

Review and decide control-plane change proposals.

A proposal is a human-gated suggested change (a config diff, a model swap)
raised by the operator or a Tune detector. You propose, list, show, approve,
reject, apply and roll back. Two settings, both off by default, apply some
proposals without you: control_plane.cost_tuning_auto_apply and
config_assistant.auto_apply.

## vornikctl control-plane apply

Apply an APPROVED proposal (hot-reload; auto-rolls-back on failure)

```
vornikctl control-plane apply <proposal-id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--ack-daemon` | `false` | Acknowledge a daemon-scope change affects every project |
| `--author` |  | Accepted for older scripts; the ledger records who signed in |

## vornikctl control-plane approve

Approve a DRAFT proposal (you must not be its proposer)

```
vornikctl control-plane approve <proposal-id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | A name for you; the ledger records who signed in instead. A name equal to the proposer's is refused (defaults to $USER) |

## vornikctl control-plane diagnose

Diagnose a project/task from its logs & metrics (read-only unless --propose)

Run a single-shot diagnosis: the daemon assembles an evidence bundle
(recent failed/successful executions, metrics, logs, known failure patterns)
and asks the configured LLM for a root cause. Read-only by default; with
--propose it may file a review-only DRAFT proposal (never auto-applied). Any
suggested change carrying a secret or an external URL is rejected before a
proposal is filed.

<focus> is a task id (task_...) or a project id / substring.

```
vornikctl control-plane diagnose <focus> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit the raw verdict JSON |
| `--propose` | `false` | File a review-only DRAFT proposal from the diagnosis (never auto-applied) |

## vornikctl control-plane journal

Config-apply journal: list open rows, resolve a row parked in DRIFT (admin key)

## vornikctl control-plane journal list

List the open config-apply journal rows (DRIFT rows block their projects)

```
vornikctl control-plane journal list
```

## vornikctl control-plane journal resolve

Resolve a DRIFT row: --keep the files as they are, or --restore the prior content

Resolve a config-apply journal row parked in DRIFT, which unblocks its projects.

--keep accepts the files as they are and writes nothing. When every file holds
the content the proposal wrote and the proposal is APPROVED, the row and the
proposal are marked APPLIED. When the proposal is no longer APPROVED (for
example REJECTED), the row is closed as FAILED with a note that you kept the
files, and the proposal is left as it is. When a file was edited by hand, the
row is marked FAILED and an APPROVED proposal is retired.

--restore writes back the content each file had before the apply (overwriting
a hand edit), removes a file the apply created when it still holds what the
apply wrote, and reloads. The row is marked REVERTED and the proposal stays
APPROVED.

Requires an admin key. Every resolve is audited. Resolving an already
resolved row the same way changes nothing.

```
vornikctl control-plane journal resolve <journal-id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | A name kept in the audit beside who signed in, who is the one recorded on the row (defaults to $USER) |
| `--keep` | `false` | Accept the files as they are (no file is written) |
| `--restore` | `false` | Write the prior content back (overwrites a hand edit) |

## vornikctl control-plane proposals

List control-plane proposals

```
vornikctl control-plane proposals [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON |
| `-p`, `--project` |  | Filter by project ID |
| `-s`, `--status` |  | Filter by status (DRAFT/APPROVED/REJECTED/APPLIED/ROLLED_BACK) |

## vornikctl control-plane propose

Raise a control-plane proposal (writes a DRAFT for review)

```
vornikctl control-plane propose [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--blast-radius` | `project` | model \| project \| swarm \| daemon |
| `--diff` |  | The proposed change (diff / patch text) |
| `--kind` | `config` | config \| model \| scaffold |
| `--rationale` |  | Why |
| `--title` |  | One-line title (required) |
| `-p`, `--project` |  | Affected project (omit for a daemon-scope proposal) |

## vornikctl control-plane reject

Reject a DRAFT proposal

```
vornikctl control-plane reject <proposal-id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | Accepted for older scripts; the ledger records who signed in |

## vornikctl control-plane rollback

Roll an APPLIED proposal back to its pre-apply snapshot

```
vornikctl control-plane rollback <proposal-id>
```

## vornikctl control-plane show

Show a single proposal (full diff + rationale)

```
vornikctl control-plane show <proposal-id>
```

## vornikctl credential

List, set and remove operator credentials (Enterprise Edition; the console's Credentials page, from a shell)

Operator credentials are values stored encrypted in the daemon's credential
store and referenced from config as secret://NAME. The credential store is an
Enterprise Edition feature: a Community daemon refuses these verbs, and its
secrets stay in the env files. These verbs call the admin API with an
admin-class key (VORNIK_API_KEY); every write is audited and never records the
value. On a managed instance, use the operations address.

## vornikctl credential import-env

Move the secrets your configuration uses from env files into the credential store

Reads the daemon's env files (vornik.env, secrets/env, secrets/*.env) and lists
each name: "move" when config.yaml references it outside database:, a project
*_env field names it, or it is in project-secrets.env; "left" otherwise, with
the reason. Names referenced under database: stay on disk: they open the
store. Nothing is written without --apply. Values are never printed.

With --apply, each moved name is stored through the admin API (admin-class
VORNIK_API_KEY, audited). Its line is removed only when the file is unchanged
since it was read and the line's value is the stored one.

```
vornikctl credential import-env [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--apply` | `false` | Store the credentials and remove the moved lines (default: print the plan only) |
| `--config` |  | Path to config.yaml (default: the daemon's search order) |

## vornikctl credential list

List operator credentials and the names the config needs (never a value)

```
vornikctl credential list
```

## vornikctl credential remove

Remove an operator credential from the store

```
vornikctl credential remove NAME [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--yes` | `false` | Do not ask for confirmation at a terminal |

## vornikctl credential set

Store or replace an operator credential, the value read from standard input

Reads the value from standard input (one trailing newline is stripped):

  printf '%s' "$TOKEN" | vornikctl credential set CONTEXT7_API_KEY

It refuses a terminal on standard input, so the value is never typed where it
is echoed, and it never appears in an argument.

```
vornikctl credential set NAME
```

## vornikctl deps

Install, inspect and prune project dependency trees

## vornikctl deps install

Install the dependencies that projects declare, inside their agent image

Install the lockfiles a project declares under dependencies: into the
dependency cache, running pip or go INSIDE the agent image its roles use. Agent
containers mount the result read-only, so they need no network for it. Run on
the host that runs the agent containers, as the user that runs the daemon; on a
multi-node deployment, on each node. Only images already present on this host
are used (never pulled): the image comes from the project's swarm config.

pip (a hash-pinned requirements file): every role must use images that agree on
one Python, since one tree serves them all. Source distributions are refused
(--only-binary=:all:), so no package build code ever runs, and a lockfile that
does not pin every dependency with a hash is refused. The install fetches from
the package index.

go (the module's go.sum, with go.mod beside it): downloads the modules from
proxy.golang.org, checked against go.sum. Private modules, replace lines with a
local path, and more than one module per project are not supported. Run the
command again whenever go.mod or go.sum changes: until then the project's steps
refuse to start.

--from <directory> installs offline, with no network at all, from a directory
filled on a connected host: Python wheels at its top, Go modules under go/. A
failed connected install prints the command that fills it. Offline, a Go module
whose hash go.sum does not list is refused.

The lock files are those of the project's checkout and, for a project whose
tasks start from origin, also those of its branch as the checkout last fetched
it. The output names the commit.

--reinstall installs every declared tree again and puts it in the place of the
one that is there. Use it when the project's roles moved to another image, or
when 'vornikctl deps status' says that an image was rebuilt with another
Python. The previous tree is moved aside, because running steps may still use
it, and the output says where. Projects with the same lock files share one tree.

--all installs what is missing for every active project that declares
dependencies. When nothing is missing it prints one line and starts no
container. A project that fails does not stop the others; the command then ends
with an error that names it. Run it on a timer to keep up with changed lock
files: the shipped units are vornik-deps.timer (quickstart) and
vornik-enterprise-deps.timer (packages), both off until you turn them on. Nobody
then reads a change to a lock file before it is downloaded.

--prune, with --all, then removes the trees that nothing needs any more, as
'vornikctl deps prune --apply' does. It also runs when an install failed: on a
full disk that is what lets the next one succeed.

```
vornikctl deps install <project> | --all [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--all` | `false` | install what is missing for every active project that declares dependencies |
| `--from` |  | install offline from this directory of wheels and Go modules |
| `--prune` | `false` | with --all: afterwards remove the trees that nothing needs any more |
| `--reinstall` | `false` | replace trees that are already installed, for the project's current images |

## vornikctl deps prune

Preview or remove installed trees that nothing needs any more

Each change of a lock file adds a complete tree to the dependency cache. This
command lists the trees that nothing needs any more and their size. It deletes
nothing until you add --apply.

A tree goes when all of this holds:
  - no lock file names it: not the checkout of an active project, not the branch
    of origin its tasks start from, not the checkout of a task;
  - no install and no starting step used it within --grace (default 7 days);
  - no container on this host mounts it, running or stopped.
Copies that 'deps install --reinstall' moved aside go by the last two rules.

An archived project does not keep its trees. After you restore it, run
'vornikctl deps install' for it again.

When a project, a lock file or the list of containers cannot be read, nothing
is removed, and the command names what it could not read and ends with an
error. Entries of the cache that no install recorded are never removed; the
output names them as not examined.

Run it on the host that runs the agent containers, as the user that runs the
daemon. The timer units run it after each install, with the default grace time.

```
vornikctl deps prune [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--apply` | `false` | actually delete the trees (default: preview only) |
| `--grace` | `168h0m0s` | keep a tree that was installed or used within this time (at least 1h) |

## vornikctl deps status

Show each project's dependency trees and whether they are installed

```
vornikctl deps status [project]
```

## vornikctl devices

List, revoke or remove approver devices

## vornikctl devices list

List approver devices (revoked ones with --all)

```
vornikctl devices list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--all` | `false` | Also list revoked devices |
| `--json` | `false` | Print JSON (every device, revoked ones included) |

## vornikctl devices remove

Delete a revoked approver device from the list; a live one is refused

Delete a revoked approver device. Its label stays in the admin audit (device.remove), because approval records name a device by id. A live device is refused: revoke it first.

```
vornikctl devices remove <device_id>
```

## vornikctl devices revoke

Revoke an approver device

```
vornikctl devices revoke <device_id>
```

## vornikctl doctor

Diagnose and repair common issues

Run diagnostic checks against the vornik daemon and optionally fix issues.

Operational state:
  stale_leases          Tasks stuck in LEASED/RUNNING with expired leases
  orphaned_watchers     Telegram watchers for tasks already completed/failed
  stuck_executions      Executions in RUNNING/PENDING for over 1 hour
  task_state_audit      Terminal tasks with leaked lease fields

Schema & storage:
  config_validation     Validate all project/swarm/workflow YAML configs
  workflow_swarm_compat Flag (project, workflow) pairs whose swarm can't satisfy the workflow's roles, and roles asked for subtasks they may not create
  role_prompt_sanity    Lint swarm role prompts: tool refs vs allowedTools, output shape, untrusted_content awareness
  project_tool_list
                        Projects whose permissions.allowedTools takes tools from their
                        roles: names the project, the roles and the tools
  forge_features        Forge features a project has switched on that its forge (GitHub
                        or GitLab) does not have: names the project, the key and the feature
  eval_suite_lint       Parse configs/evals/*.json; flag suites with missing/incompatible project/workflow/swarm
  database_schema       Verify expected tables and indexes exist (incl. 2026.4.11+ additions)
  orphan_fk_rows        Detect orphan audit / watcher rows referencing missing tasks (cost-ledger rows are kept, reported)
  orphan_worktrees      .worktrees/ subdirs of finished tasks (--fix removes them) and of unknown tasks (reported, never removed)
  preserved_work        Work a failed merge-back pinned to refs/vornik/preserved/ (recover or let expire)
  config_crlf           Config files with CRLF line endings (UI YAML-writer drift); --fix normalizes to LF
  config_template_drift Deployed configs that lack what this version's templates ship (preserve-existing
                        upgrades never apply a template fix); needs the installer's .templates baseline

Host (run by vornikctl on this host, not by the daemon — they need podman,
skopeo or systemctl, and no daemon request may run a program):
  podman_config         Check podman availability and rootless configuration
  agent_images          Verify agent images referenced in swarm configs are available
  agent_image_uid       Compare the agent image's baked uid with the keep-id mapping
  image_freshness       Deployment images vs the daemon's build (release record); --fix installs the release's agent image
  agent_image_release   What the daemon's own check of the agent image found and did (packaged installs)

Runtime:
  project_folders_shared  Several live worker nodes, and nobody said that they share the project folders
                        (runtime.project_workspace_shared)
  agent_daemon_reach    Agent containers can reach the daemon: a loopback server.address
                        refuses every role that is not daemon-only. Warns when
                        runtime.default_network shares this host's network with the agents,
                        or is not set, which gives them the internet
  env_file_freshness    Flag EnvironmentFile= entries modified after daemon
                        start (systemd reads them only at ExecStart, so
                        post-edit secrets are invisible until restart)

Security:
  api_security_posture  Flag API auth disabled with non-loopback listen address
  api_key_strength      Detect weak / placeholder API keys
  db_credential_strength Database password that is a known default, the test lane's pair, or the role/database name; states how many it examined
  db_listen_exposure    Postgres listening on a non-loopback address of this host (the firewall is not examined); states how many sockets it examined
  db_pool_headroom      This daemon's PostgreSQL pool against the server's max_connections and the connections other clients hold (database.max_open_conns); SKIPPED when the role cannot see other roles' sessions
  credential_reuse      One secret serving two purposes (database, operator API, LLM provider, ...); states how many it examined, never prints a value
  secrets_permissions   Secrets files/dirs with world-readable permissions
  config_secret_hygiene Config.yaml plaintext secrets or loose permissions (recommends ${ENV_VAR})
  chat_senders_without_access Telegram and Slack allowlist entries whose linked account is disabled or has no access, while the allowlist still admits them (identity.channel_compat: legacy); states how many it examined, names nobody
  redaction_seams       Secret scanning of chat_audit_log, chat_system_prompts, step_prompts, task_messages, execution_step_outcomes signals and memory_retrieval_audit queries before persist; warns when off, with rows written and unscanned since boot
  synthetic_voice_replies Voice replies with synthesised speech (AI Act Art 50(2)): off by default; warns when on (accepted single-layer marking, with its basis) or when asked for without the acknowledgement
  secret_store_key      The key of the stored credentials and MCP sign-ins: missing or wrong while any exist is an error
  credentials_in_env_files Secrets the config uses still in a plaintext env file (move them with vornikctl credential import-env), in both a file and the store, or shadowed; states how many it examined, never a value
  approver_devices      Agent approvals: a warning when an agent namespace exists with no paired device or no push
  agent_namespace_budget Agent namespaces whose project budgets sum above the approved ceiling, naming the waiting cover request
  agent_model_catalogue Agent role models: agent_admin.models entries not offered to agent roles (no route, a command-line provider, or remote without an exact price)
  agent_connections_cgnat Approved agent API and MCP servers resolving to CGNAT 100.64.0.0/10 (a Tailscale peer); ERROR for each not on private_api_hosts, which the dial refuses; states how many it examined
  agent_private_hosts_unused agent_admin.private_api_hosts entries no approved agent connection uses (reach an agent could still ask for); states how many it examined
  push_credential_not_sent Approved schedules and event subscriptions that push without their stored credential, because the address is http; names the host and the project or namespace; states how many it examined
  memory_provenance_clone Daemon-only provenance clones (memory.provenance_clone): usable or refused, and the sweep's last fetch of the trusted branch
  agent_refusal_burst   Agent namespaces with 20 or more refused agent-admin calls in the last hour (a loop or a probe); states how many it examined
  memory_sensitivity_cap Roles with memorySearch.maxSensitivity: how many of their project's chunks carry each tier and how many the cap admits; warns when a cap admits none
  a2a_corpus_walk       A2A caller keys whose tasks retrieved more than 500 distinct memory chunks in the last 24 hours; names the key and count, never the chunks; states how many it examined
  control_plane_restore_reload The last config reload the control plane made and could not confirm (rejected, timed out, or stuck), with its remedy; ERROR until a later one succeeds
  reminders_undelivered Reminders that expired undelivered (three failed sends, a task that could not be created, or a schedule that could not re-arm) and were due in the last 7 days; states how many it examined
  agent_change_stays_applied Agent-admin changes refused to the agent whose rollback failed and that are still applied (last 30 days); states how many it examined

Models:
  model_health          Role-pinned models with high recent failure rate or
                        degenerate output; RECOMMENDS the role's modelFallback
                        (diagnostic only — never auto-switches a model)
  model_calls_live      Model calls failing SINCE DAEMON START, per (model, call
                        site). Covers EVERY call site, including the memory
                        workers (classifier/titler/reranker/graph) that
                        model_health does not enumerate. One HTTP 410 (the
                        provider retired the model) is reported at once:
                        ERROR while a role or tier still uses it
  model_route_coverage  Role-pinned models that don't resolve to a chat
                        model_route prefix or are missing from pricing.yaml
  chat_model_fallback   chat.model with no twin in chat.router.model_fallbacks,
                        or a twin on the same provider (one quota for both)
  model_tiers           What each model tier roles name resolves to; warns on
                        a tier or role mapping that cannot take effect. A role
                        on the setup model is never a warning
  role_output_cap       A role model with a declared reasoning level, or a
                        fallback with no model_limits entry of its own, whose
                        output cap (after the route's cap) is under 32768; or a
                        size set for the model or role that the route's cap
                        lowers to under 32768
  role_thinking_cap     A role model's thinking cap that is not below its reply
                        limit, or that has no reasoning level beside it
  write_judge           Projects in taint-lineage mode judge whose judge is not
                        of another model family than the models that work
  independent_checkers  Workflow steps with independent_of whose model is not of
                        another family than that of the steps they check

Cost & budget:
  pricing_coverage      Models in swarm configs missing from pricing.yaml
  pricing_drift         Prices disagreeing with the pinned upstream snapshot
  autonomy_budget_guard Autonomy-enabled projects with no hard $ cap
  budget_utilisation    Projects at ≥80%% of daily or monthly hard cap
  dispatcher_role       When telegram.dispatcher_project_id is set,
                        the chosen project's swarm should declare a
                        "dispatcher" role so dashboard role+model
                        aggregation rows align with the swarm catalogue.

Use --fix to automatically repair stale_leases, orphaned_watchers,
stuck_executions, task_state_audit, orphan_fk_rows, orphan_worktrees,
secrets_permissions, and dispatcher_role findings. It also replaces an agent
image that is not the one of the daemon's release (image_freshness): it
downloads the release's image by its signed digest and keeps the old one as
vornik-agent:previous. Run it as the user that runs the daemon. Schema, runtime,
security posture, pricing, and budget checks are diagnostic only
because they require operator config changes or external runtime actions.

With API authentication enabled, daemon-backed doctor requires an admin-class
API key. A plain project or agent key is not sufficient. Use --offline when
the daemon is unavailable or admin credentials are not configured locally.

```
vornikctl doctor [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--fix` | `false` | Automatically repair detected issues |
| `--json` | `false` | Output in JSON format |
| `--offline` | `false` | Run static checks WITHOUT the daemon (config parse, DB reachability, migration state, recent journal errors) — the escape hatch when the daemon won't start |

## vornikctl doctor ack

Acknowledge a config_template_drift finding you have decided not to take

Record that you decline what config_template_drift currently reports for one
deployed config file, e.g.

  vornikctl doctor ack config_template_drift workflows/dev-pipeline.md

The acknowledgement covers that file's findings AS THEY ARE NOW: a later
template change, a new removal or an edit to a canonical override re-opens the
row, because it is a new decision. Requires an admin key. Only
config_template_drift is acknowledgeable.

```
vornikctl doctor ack <check> <file>
```

## vornikctl doctor feature

Show feature-doctor diagnoses (all features, or one by id)

Query the daemon's feature-doctor surface and render a status table.

Without an id argument, all registered features are listed with their
current status (ok/ready/blocked/degraded/unknown).

With an id argument, full prereq detail (including remediation hints for
unmet prereqs) is shown for that feature.

Exit code 1 when any feature is blocked or degraded.

With API authentication enabled, this daemon-wide readiness view requires
an admin-class API key.

```
vornikctl doctor feature [id] [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |

## vornikctl doctor feature enable

Propose (or apply) enabling a feature via the feature doctor

Compute the gate changes required to enable a feature and optionally apply them.

Without --apply (dry-run): prints the proposed gate changes and apply
mechanism. No config is mutated.

With --apply: sends the changes to the daemon, which:
  1. Backs up config.yaml
  2. Writes all gate changes (comment-preserving)
  3. Triggers a config reload
  4. Runs the feature's verify check
  5. Rolls back to the backup on any failure

This command requires admin credentials (VORNIK_API_KEY must be an admin key
when auth is enabled).

```
vornikctl doctor feature enable <id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--apply` | `false` | Apply the gate changes (default: dry-run only) |

## vornikctl execution

Manage executions

Inspect and list workflow executions in the vornik control plane.

## vornikctl execution exchanges

List a step's recorded model exchanges, or export them as a replay recording

List every model request/response pair the chat proxy recorded for the step —
seq, iteration, model, tokens, duration, how many secrets were redacted, and
the finish reason. Recorded only for projects with recording.llm_exchanges
set; a step of any other project prints nothing. With --export the same rows
are written as the JSONL recording the replay server consumes, so a test can
replay the step's model without the model.

```
vornikctl execution exchanges <executionId> <stepId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--export` |  | Write the step's exchanges as a JSONL recording to this path instead of printing the table |

## vornikctl execution input

Print the task.json the executor handed the step's container

Print the step's input file as the daemon stored it — the task.json the
executor wrote for the container, redacted at write (step-I/O persistence design
§5). A [REDACTED:type] marker stands where the container saw a value; do not read
the stored file as what the container saw where one appears. Bare JSON on stdout
so it pipes into jq; --export writes it 0600. Empty for a step run before the
daemon persisted boundary files, and for a step no container ran.

```
vornikctl execution input <executionId> <stepId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--export` |  | Write the file to this path (0600) instead of printing it |

## vornikctl execution inspect

Inspect an execution

Get detailed information about an execution by ID.

```
vornikctl execution inspect <executionId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |

## vornikctl execution list

List executions

List executions for a project, optionally filtered by task or status.

```
vornikctl execution list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--all` | `false` | Show every execution instead of aggregating retries by task |
| `--json` | `false` | Output in JSON format |
| `-p`, `--project` |  | Project ID (required) |
| `-s`, `--status` |  | Filter by status (PENDING, RUNNING, COMPLETED, FAILED, CANCELLED) |
| `-t`, `--task` |  | Filter by task ID |

## vornikctl execution prompt

Print what a step's model was told at its first request

Print the step's first model request as the daemon stored it — the system
prompt, the user content and the tools array — content-addressed and redacted at
write. Model-visible means persisted: a step that failed in prompt assembly
leaves this behind, so read it before blaming the tool. Empty for a step run by
an agent image that predates step-prompt persistence.

```
vornikctl execution prompt <executionId> <stepId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--part` |  | Print one part only: system, user or tools |

## vornikctl execution rate

Record your verdict on what an execution produced

Record, change or withdraw YOUR rating of an execution.

Re-rating replaces your previous verdict — an operator's first reaction
to a digest is not their considered one. A second operator's rating is a
separate row, never an overwrite.

The rater is resolved from your credentials, so the deployment needs
per-operator API keys; one shared service key has no identity to record.

```
vornikctl execution rate <execution-id> [up|down] [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--clear` | `false` | Withdraw your rating of this execution |
| `--reason` |  | Optional one-line reason (max 500 chars). A down-vote never requires one. |

## vornikctl execution result

Print the result.json the step's container handed back

Print the step's result file as the daemon read it back — whole, after the
result_json secrets checkpoint, even when it did not parse (that is the case
where keeping it has value). Bare JSON on stdout so it pipes into jq; --export
writes it 0600, which is how a replay fixture's expected_result.json is taken
from the production run rather than from the first replay.

```
vornikctl execution result <executionId> <stepId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--export` |  | Write the file to this path (0600) instead of printing it |

## vornikctl init

Initialize vornik resources

## vornikctl init project

Create a project YAML config

Create a project config under configs/projects, validate it against the registry, and optionally print it with --dry-run.

```
vornikctl init project <name> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--autonomy` | `false` | Enable autonomy in the generated project |
| `--config-dir` |  | Registry config directory (default: VORNIK_CONFIGS_DIR or ./configs) |
| `--display-name` |  | Human-readable project name |
| `--dry-run` | `false` | Print generated YAML instead of writing it |
| `--force` | `false` | Overwrite an existing project file |
| `--goal` |  | Autonomy goal |
| `--param` | `[]` | Template parameter (repeatable). Format: name=value |
| `--swarm` | `basic-swarm` | Swarm ID |
| `--template` |  | Materialise from a template slug (e.g. personal-assistant, news-feed). Bypasses the built-in YAML generator; use --param name=value to set template parameters. |
| `--workflow` | `adaptive` | Default workflow ID |

## vornikctl init swarm

Create a SWARM.md config from a preset template

Generate a new swarm config by copying one of the built-in preset
templates and rewriting its swarmId to the name you pass. The generated
file is a WORKFLOW.md-style SWARM.md (YAML frontmatter + Markdown body)
and is validated against the full registry before it lands on disk.

Available presets (use --list to see the one-line description of each):
  basic            lead + coder + reviewer — minimal code swarm
  dev              lead + feasibility + analyst + coder + tester + reviewer + scout + architect — full code stack
  research         lead + researcher + writer — good for digest / scan / summary projects
  companion-ingest reviewer + analyst + summarizer + rag-ingester — companion swarm with async-ingest role

Examples:
  vornikctl init swarm my-swarm --template basic
  vornikctl init swarm itpe-triage --template research --dry-run
  vornikctl init swarm my-ingest-swarm --template companion-ingest --force
  vornikctl init swarm --list

```
vornikctl init swarm <name> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--config-dir` |  | Registry config directory (default: VORNIK_CONFIGS_DIR or ./configs) |
| `--dry-run` | `false` | Print generated SWARM.md instead of writing it |
| `--force` | `false` | Overwrite an existing swarm file |
| `--list` | `false` | List available preset templates and exit |
| `--template` | `basic` | Preset template: basic \| dev \| research \| companion-ingest |

## vornikctl instinct

Inspect, retire, export, and import learned instincts

Browse the continuous-learning instinct layer.

Instincts are confidence-scored learned patterns ("in situation T,
action A held") mined from the audit spine. They are advisory: surfaced
as evidence behind their own gates, never auto-applied.

list / show / retire operate against the running daemon's
/api/v1/instincts surface. export / import are the cross-deployment
sharing primitive — export pulls matching instincts into a portable
frontmatter file; import parses + validates such a file.

## vornikctl instinct demote

Demote every active lesson of one shape to candidate

Set every active or promoted instinct of one shape to candidate.

The one shape is retry-resolved: "retrying the step resolved the <class>
failure". Such a lesson's cases are exactly the retries of its class, so its
success rate is the plain retry rate and it carries no lesson. New ones are
never promoted; this command demotes the ones already active, which feed the
failure playbooks, the architect's recovery priors and auto-apply. Each
demotion writes an admin audit row. --dry-run lists without changing.
Needs an admin key.

```
vornikctl instinct demote --shape retry-resolved [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--dry-run` | `false` | List what would be demoted; change nothing |
| `--json` | `false` | Output JSON instead of a table |
| `--project` |  | Only this project's instincts |
| `--shape` |  | Lesson shape to demote (retry-resolved) |

## vornikctl instinct export

Export matching instincts to a portable frontmatter file

Export pulls instincts matching the filter out of the running daemon
and writes them in the LLD frontmatter shape (a YAML document with a
top-level instincts: list). The structured trigger is emitted as a
nested map; it round-trips to the trigger_json column on import.

  vornikctl instinct export --domain recovery -o recovery-instincts.yaml

```
vornikctl instinct export [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--domain` |  | Filter by domain |
| `--min-confidence` | `0` | Only instincts with confidence >= this (0-1) |
| `--project` |  | Filter by project ID |
| `--scope` |  | Filter by scope |
| `--status` |  | Filter by status |
| `-n`, `--limit` | `1000` | Maximum rows to export (1-1000) |
| `-o`, `--output` |  | Write to file instead of stdout |

## vornikctl instinct import

Parse + validate a portable instinct frontmatter file

Import reads a SWARM instinct frontmatter file (as produced by
'vornikctl instinct export'), validates every entry, and reports the
parsed instincts.

Verify-only: this slice has no instinct-create write path (instincts are
mined by the daemon's extraction worker, not hand-injected), so import
never mutates the daemon — it confirms the file is well-formed and shows
what it carries.

```
vornikctl instinct import <file> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--dry-run` | `false` | Parse + validate only (default behaviour; kept for symmetry) |
| `--json` | `false` | Output the parsed instincts as JSON |

## vornikctl instinct list

List instincts (filterable by domain, scope, project, status, confidence)

Show instincts from the running daemon, highest confidence first.

Filters compose with AND. Default limit 100; max 1000.

  vornikctl instinct list --domain recovery --status active
  vornikctl instinct list --project assistant --min-confidence 0.6

```
vornikctl instinct list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--domain` |  | Filter by domain (recovery\|cost\|quality\|retrieval\|workflow) |
| `--json` | `false` | Output JSON instead of table |
| `--min-confidence` | `0` | Only instincts with confidence >= this (0-1) |
| `--project` |  | Filter by project ID |
| `--scope` |  | Filter by scope (project\|global) |
| `--status` |  | Filter by status (candidate\|active\|promoted\|retired) |
| `-n`, `--limit` | `100` | Maximum rows to return (1-1000) |

## vornikctl instinct retire

Retire an instinct (advisory — it stays for audit)

Flip an instinct to status=retired. Advisory only: the row stays
for audit and nothing about agent behaviour changes — it is simply
removed from the advisory surfaces. Idempotent.

```
vornikctl instinct retire <id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |

## vornikctl instinct show

Show a single instinct by id

```
vornikctl instinct show <id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |

## vornikctl key

Manage per-project API keys

Create, list, rotate, and revoke DB-backed bearer tokens scoped to a
single project. The token's bound project is the authoritative cost-row
target — X-Vornik-Project-ID header overrides are IGNORED for DB-backed
keys, closing the cross-project billing leak that the legacy static-key
path allowed.

The secret returned by 'create' and 'rotate' is shown ONCE on stdout.
Capture it now; the daemon stores only a sha256 hash and cannot recover
the raw key later.

## vornikctl key create

Mint a new API key for a project

Generate a new sk-vornik-<project>.<random> token. The raw secret is printed ONCE.

```
vornikctl key create [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--expires` |  | Expiration (RFC3339 or duration like 30d, 6m, 1y). Empty = never. |
| `--json` | `false` | Emit JSON instead of human text |
| `--name` |  | Operator-friendly label (required) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl key list

List API keys for a project (no secrets returned)

```
vornikctl key list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--all` | `false` | Also list retired (revoked or expired) keys |
| `--json` | `false` | Emit JSON instead of a table (every row the API returns) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl key remove

Delete a retired (revoked or expired) key now; a live key is refused

Delete a revoked or expired key from the project's list at once. The
retention sweep would delete it 7 days after it retired. A live key is
refused: revoke it first. The removal is audited (key.remove).

```
vornikctl key remove <keyID> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-p`, `--project` |  | Project ID (required) |

## vornikctl key revoke

Soft-delete an API key (idempotent)

```
vornikctl key revoke <keyID> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--yes` | `false` | Do not ask for confirmation at a terminal |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl key rotate

Mint a new key with the same name + expiry; revoke the old

```
vornikctl key rotate <keyID> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON instead of human text |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl key update

Update an existing key's allowed_workflows list or push capability

Add, remove, or replace workflows on a key's allowed_workflows
list without minting a new secret. Three modes, mutually exclusive
per invocation:

  --add-workflow X[,Y]      append X (and Y) to the current list
  --remove-workflow X[,Y]   drop X (and Y) from the current list
  --set-workflows X,Y,Z     replace the list wholesale; pass '' to
                            mean "every workflow the project permits"

To flip git-push access on a key use one of the mutually exclusive flags:

  --allow-push              grant git-push access over HTTPS
  --disallow-push           revoke git-push access

To change a key's lifetime spending cap:

  --budget-usd N            set the cap to N USD (above 0)
  --no-budget-cap           clear the cap

Add / remove modes fetch the current list, mutate, and PUT the
result — last writer wins on concurrent edits. Set mode is the
raw PUT.

On a key minted with 'vornikctl key create' (no client kind), a
non-empty list also confines the key to the A2A routes of those
workflows, /a2a/v1/agents/<project>/<workflow>: it can no longer
read the project's tasks, memory or keys over the REST API.

Examples:
  vornikctl key update -p my-project --add-workflow=rag-ingest <keyID>
  vornikctl key update -p my-project --remove-workflow=doc-review <keyID>
  vornikctl key update -p my-project --set-workflows=research-gather,rag-ingest <keyID>
  vornikctl key update -p my-project --set-workflows='' <keyID>   # = every project workflow
  vornikctl key update -p my-project --allow-push <keyID>
  vornikctl key update -p my-project --disallow-push <keyID>
  vornikctl key update -p my-project --budget-usd=40 <keyID>
  vornikctl key update -p my-project --no-budget-cap <keyID>

```
vornikctl key update <keyID> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--add-workflow` | `[]` | Workflow ID(s) to append to allowed_workflows. Repeatable / comma-separated. |
| `--allow-push` | `false` | Grant git-push access over HTTPS to this key. |
| `--budget-usd` | `0` | Set the key's lifetime spending cap in USD (above 0); the key's spend is counted as delegate's budget check counts it |
| `--disallow-push` | `false` | Revoke git-push access over HTTPS from this key. |
| `--json` | `false` | Emit JSON instead of human text |
| `--no-budget-cap` | `false` | Clear the key's spending cap |
| `--remove-workflow` | `[]` | Workflow ID(s) to drop from allowed_workflows. Repeatable / comma-separated. |
| `--set-workflows` | `[]` | Workflow ID(s) replacing allowed_workflows. Empty value (--set-workflows='') clears the list = every project workflow. |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl knowledge

Manage knowledge skills (cross-project reach)

Operator surface for the knowledge-skill store.

A knowledge skill authored in one project can be promoted to GLOBAL so it
injects into every project's roles — e.g. a skill captured from a Claude
companion session becomes available to every other project's autonomy
roles. Promotion does not change a skill's maturity; an approved skill
stays approved.

## vornikctl knowledge rollup

Show whether a knowledge skill's outputs are rated worse than comparable ones

Compare how operators rated executions this skill was injected into
against comparable executions in the same project and workflow that it was not.

Reported per (project, workflow), never pooled: a digest and a code review are
not comparable outputs. Every figure is printed beside its baseline and the
coverage of both arms — a rating exists only where someone chose to write one,
so a difference between two differently-watched arms measures who was watching.

Advisory only. Nothing retires a skill on this.

```
vornikctl knowledge rollup <skill-id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--window-hours` | `0` | Measurement window in hours (0 = the daemon's default of one week) |

## vornikctl knowledge set-global

Promote a knowledge skill to GLOBAL (injects into ALL projects)

```
vornikctl knowledge set-global <skill-id>
```

## vornikctl knowledge set-project

Demote a knowledge skill to project-only (its home project)

```
vornikctl knowledge set-project <skill-id>
```

## vornikctl mcp

Inspect and call MCP tools wired to a project

## vornikctl mcp call

Invoke one MCP tool directly (debug path; skips the LLM)

Invoke one MCP tool by its qualified name (mcp__{server}__{tool}) and
print the result. Arguments are a JSON object supplied via --args. Use
this to prove a scraper / gmail / github connection is live without
spinning up an agent container and paying for an LLM call.

Examples:
  vornikctl mcp tools -p family
  vornikctl mcp servers
  vornikctl mcp call -p family --tool mcp__scraper__web_fetch \
      --args '{"url":"https://example.com","text_only":true,"max_bytes":2000}'

(project_id is supplied by the daemon from -p, so don't pass it. allowed_hosts
defaults to the URL's own host; pass it only when you expect a redirect to a
different domain. A bare "*" is rejected — enumerate the domains instead.)

```
vornikctl mcp call [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--args` | `{}` | Arguments as a JSON object (default "{}") |
| `--json` | `false` | JSON output instead of the plain-text response body |
| `--tool` |  | Qualified tool name: mcp__{server}__{tool} (required) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl mcp connect

Grant an MCP server access via OAuth (prints a URL and waits)

Start the OAuth consent flow for one MCP server.

Prints the resource and scopes being requested, then an authorization URL to
open in a browser. The daemon's own callback completes the exchange; this
command waits for it and then verifies that the recorded grant matches what was
requested.

Omit --project for a daemon-level server (config.yaml's mcp.servers). NOTE that
a daemon-level grant is reachable from EVERY project on the daemon.

Examples:
  vornikctl mcp connect atlassian -p my-project
  vornikctl mcp connect n8n

```
vornikctl mcp connect <server> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-p`, `--project` |  | Project ID (omit for a daemon-level server) |

## vornikctl mcp disconnect

Revoke Vornik's stored OAuth grant for an MCP server

Delete the stored OAuth grant for one MCP server.

The server's auth: block in config is untouched, so reconnecting needs no config
change. This does NOT revoke the grant at the vendor — do that in their console
if you want the authorization itself withdrawn.

```
vornikctl mcp disconnect <server> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-p`, `--project` |  | Project ID (omit for a daemon-level server) |

## vornikctl mcp oauth-status

Show the stored OAuth grant for an MCP server

```
vornikctl mcp oauth-status <server> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | JSON output |
| `-p`, `--project` |  | Project ID (omit for a daemon-level server) |

## vornikctl mcp servers

List the daemon-level MCP server inventory

List every MCP server declared at the daemon level (top-level
mcp.servers block) with its reachability state and the tool catalog
each advertises. Listing a server here does NOT grant any project
access to its tools — that still requires editing the project's own
mcp.servers list.

```
vornikctl mcp servers [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | JSON output instead of the table |

## vornikctl mcp tools

List tools a project's MCP servers advertise

```
vornikctl mcp tools [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | JSON output instead of the table |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory

Operate on project memory chunks

Administrative commands for per-project RAG memory (project_memory_chunks).

## vornikctl memory audit

List unvalidated chunks (default: unverified + legacy)

Show chunks awaiting validation review. The default filter targets
the two states an operator cares about for content quality:
- unverified: freshly ingested chunks the system hasn't validated yet
- legacy:     chunks pre-dating the 2026.4 memory-hardening migration

Pass --status to narrow to a specific subset (e.g. --status legacy to
hand-audit the legacy backlog). The output is project-scoped so a typo
can't dump the whole deployment.

For per-chunk correction, use the dispatcher's memory_correct chat
tool (faster — embed similarity finds the wrong claim automatically).

```
vornikctl memory audit [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--full` | `false` | Show full chunk preview (~200 chars) instead of the one-line summary |
| `--json` | `false` | Emit JSON instead of a table |
| `--status` | `[]` | Filter by validation_status (repeatable). Default: unverified,legacy. |
| `-n`, `--limit` | `100` | Max rows (1-500) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory backfill-entity-mentions

Reconstruct entity→chunk links the extractor failed to record (dry-run by default)

Restore entity_mentions rows that the graph pipeline never wrote.

WHY THEY ARE MISSING. Until 2026-08-21 the pipeline wrote a mention row only
when the entity extractor returned a usable character span, and it discarded the
error when the insert failed. An entity whose offsets the model omitted, or got
out of range, therefore had no mention row for its entire life — while being
perfectly live data.

WHY THAT MATTERS. entity_mentions is how every deletion path decides whether an
entity still belongs to a surviving chunk. An entity with no mention reads as
stranded even when a live chunk produced it, which cuts both ways: it can be
pruned as an orphan, and erasing or evicting a DIFFERENT chunk that did mention
it destroys a row the survivor legitimately produced.

WHY IT IS REPAIRABLE. knowledge_edges.source_chunks records which chunks
evidenced an edge, and the relationship stage builds edges only from entities
resolved in that chunk. An edge citing a chunk that still exists is therefore
direct evidence that the chunk mentioned both endpoints. The link is
reconstructed from what the pipeline DID record, not invented.

The offsets are not reconstructable and are not guessed: rows land with
char_start 0 and char_end NULL — exactly what the fixed pipeline writes when the
extractor returns no span.

Additive only. It inserts rows and deletes nothing, so the worst case if the
reasoning is wrong is a link that keeps an entity alive rather than one that
removes it. Idempotent; safe to re-run.

Scoped to entities with NO mention at all. An entity missing one mention among
several still reads as live to every consumer, so repairing it would change
nothing and widen a targeted repair into a rewrite of the table.

Examples:
  vornikctl memory backfill-entity-mentions
  vornikctl memory backfill-entity-mentions --project assistant --execute

```
vornikctl memory backfill-entity-mentions [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--execute` | `false` | actually write the rows; without it this is a read-only preview |
| `--project` |  | limit to one project (default: every project) |

## vornikctl memory backfill-titles

Generate LLM topic labels for chunks with NULL content_title

Walk project_memory_chunks rows where content_title IS NULL and ask the
configured Titler LLM (memory.titler.model in vornik.yaml) to generate a
short topic label for each. The label powers the operator vector-cloud
UI: chunks without one fall back to their first markdown heading and
then to the source filename, which is usually noise.

The daemon does the work — this command just drives it batch by batch
and prints progress. Safe to interrupt and re-run; it always resumes
from wherever it left off because the query selects WHERE content_title
IS NULL.

Examples:
  vornikctl memory backfill-titles                    # title everything
  vornikctl memory backfill-titles --dry-run          # count only
  vornikctl memory backfill-titles --batch-size 5     # smaller batches
  vornikctl memory backfill-titles --max 100          # stop after 100

```
vornikctl memory backfill-titles [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--batch-size` | `10` | Chunks per LLM-call batch (1-100) |
| `--dry-run` | `false` | Only report how many chunks are missing a title |
| `--json` | `false` | Emit JSON summary instead of human-readable progress |
| `--max` | `0` | Stop after this many chunks have been processed (0 = unlimited) |

## vornikctl memory cache-stats

Show LLM cache effectiveness (embedding + response)

Report row counts, lifetime hits, $ saved, and on-disk size for the
embedding cache (Phase D — keyed on content_hash+model) and the
response cache (Phase E — keyed on model+purpose+prompt). Both
caches must be enabled in the daemon config to populate; either
or both may render as "disabled" on a fresh deployment.

Example:
  vornikctl memory cache-stats
  vornikctl memory cache-stats --json

```
vornikctl memory cache-stats [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | JSON output instead of the short-form table |

## vornikctl memory demote-self-certified

Demote chunks verified on their own producer's stamp (dry run by default)

Two classes of chunk are served verified on a stamp their own producer
wrote, which no rule now grants:

  companion       a companion deposit (producer companion:) its companion
                  stamped verified; demoted with confidence capped at 0.3
  unknown_origin  a role-of-record stamp (validator = producer, an agent
                  role) on a chunk with no artifact and no task, so its
                  origin cannot be read; demoted with confidence unchanged

A dry run by default: it prints the denominator (verified chunks in the
project), each class's count with up to five chunk ids, and what it does not
read (superseded and refuted chunks).

--apply (with --reason) demotes both classes as ONE audited event; the prior
status, validator and confidence of every changed chunk are kept, and
--restore <event-id> puts them back where nothing has changed them since.

Always runs against the configured database. Run the dry run first.

```
vornikctl memory demote-self-certified [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--actor` |  | Who runs it (default: the OS user) |
| `--allow-self-certified` | `false` | With --restore: reinstate the self-certified stamps the event removed |
| `--apply` | `false` | Write the demotion (or the restore); without it this is a dry run |
| `--reason` |  | Why (required with --apply); recorded on the event |
| `--restore` |  | Restore the prior state an earlier --apply event changed |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory dlq

Inspect and replay chunks in the memory embed DLQ

The memory DLQ (memory_embed_dlq table) holds chunks the embed worker
couldn't store on its own — embedder unavailable, dimension mismatch,
oversized content, etc. The worker auto-retries rows whose retry_after
has lapsed; permanently-parked rows (retry_count = -1) need an operator
to either fix the underlying cause and replay, or delete the chunk.

## vornikctl memory dlq list

List DLQ entries

```
vornikctl memory dlq list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of table |
| `-n`, `--limit` | `100` | Max rows (1-1000) |
| `-p`, `--project` |  | Filter by project ID |

## vornikctl memory dlq replay

Move one or more chunks back to the embed queue

```
vornikctl memory dlq replay <chunkId...>
```

## vornikctl memory epochs

List recent corpus epochs (snapshots) for a project

```
vornikctl memory epochs [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--limit` | `20` | Max epochs to show |
| `--project` |  | Project ID (required) |

## vornikctl memory evict

Permanently delete memory chunks (GDPR-style hard eviction)

Permanently delete the named project_memory_chunks rows. Cascades
through memory_embed_queue + memory_embed_dlq + entity_mentions (FK
ON DELETE CASCADE). A per-chunk tombstone row lands in
memory_eviction_audit so the deletion itself is auditable (the GDPR
compliance hook — deletion without record of the deletion is itself
non-compliant).

It also removes what the evicted chunks DERIVED, which it did not
until 2026-08-21: knowledge_entities and knowledge_edges have no
foreign key to chunks, so the entities and edges built from an
evicted chunk used to survive it and stay queryable — this command
lists GDPR requests as a use case, so that was a privacy request
answered with a partial deletion. An entity a SURVIVING chunk still
reaches is kept; only what loses its last evidence goes.

The quarantined pre-ingest copy is DELETED, not detached. The
foreign key on project_memory_quarantine.released_chunk_id is
ON DELETE SET NULL, so evicting a chunk used to null the pointer and
keep the text — and that table holds content an ingest gate
REJECTED, which is disproportionately likely to be the sensitive
kind. The FK rule is unchanged (quarantine rows outlive their chunk
by design); what changed is that a deletion meant to be permanent
removes them explicitly.

Eviction is DESTRUCTIVE and IRREVERSIBLE. For "this record is wrong,
demote it in search" use the soft-refute path (vornikctl via
memory_correct dispatcher tool) instead. Use evict only for:

  - GDPR / privacy-driven "forget this" requests.
  - Cleanup of confirmed-bad records that soft-refute leaves
    cluttering the index.
  - Cascading cleanup tied to a hard-deleted source artifact.

Requires --confirm so it can't fire from a typo. --reason is
recorded on the audit row; pass a short prose justification
(e.g. "GDPR DSAR 2026-05-20-12" or "operator: confirmed wrong
ticker"). Empty --reason still records the row but flags the
operator: get-it-right-on-the-first-call gap.

If a chunk is under a restriction (GDPR Art 18), nothing is deleted
and the command says how many are. --confirm-restricted deletes them
too; the audit row says so.

Two selectors (exactly one required):
  --chunks  explicit comma-separated chunk IDs
  --scope   every chunk under a repo_scope; --scope="" targets the
            UNTAGGED (NULL) bucket — e.g. memories ingested before
            scopes existed. Running without --confirm prints the
            match count and refuses (a built-in dry run).

Examples:
  # explicit IDs:
  vornikctl memory evict --project assistant \
      --chunks mc_abc123,mc_def456 \
      --reason "GDPR DSAR 2026-05-20-12" --confirm

  # preview, then evict the untagged (pre-scope) bucket:
  vornikctl memory evict -p acme --scope ""            # dry run (count only)
  vornikctl memory evict -p acme --scope "" \
      --reason "pre-scope cleanup" --confirm

  # evict everything under a specific (wrong/dead) scope:
  vornikctl memory evict -p acme --scope github.com/old/repo --confirm

Note: the project filter is the IDOR guard. Chunk IDs that exist
under a different project will be silently ignored — the command
reports the count actually deleted so an operator who pastes the
wrong IDs notices the discrepancy.

```
vornikctl memory evict [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--chunks` |  | Comma-separated chunk IDs to evict (one of --chunks / --scope) |
| `--confirm-restricted` | `false` | Also delete records under a restriction (GDPR Art 18) |
| `--confirm` | `false` | REQUIRED safety gate — refuses to delete without this |
| `--reason` |  | Audit-trail reason recorded on the tombstone row |
| `--scope` |  | Evict EVERY chunk under this repo_scope (one of --chunks / --scope). Pass --scope="" for the untagged (NULL) bucket — e.g. pre-scope memories. |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory feedback

Show chunk-utility analytics for a project's memory

Renders memory retrieval feedback for one project: how many chunks
are indexed, how many were actually retrieved at least once in the
window, and a sample of unretrieved chunk IDs that are auto-prune
candidates.

Sources: project_memory_chunks (indexed) + memory_retrieval_audit
(per-search rows). Empty values usually mean the audit repo isn't
wired or the schema migration hasn't run yet — see
deployments/postgres/schema/001_initial.sql.

```
vornikctl memory feedback [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--days` | `30` | Window length in days (capped at 365) |
| `--json` | `false` | Output in JSON format |
| `--sample` | `20` | Number of unretrieved chunk IDs to print (capped at 200) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory firewall

Policy-Aware Memory Firewall — inspect evaluations + mode

Read-only operator surface for the Policy-Aware Memory Firewall.

The firewall attaches policy metadata (provenance / sensitivity /
expiry / tenant / role / purpose) to every memory chunk and
emits an audit row per retrieval decision. These verbs surface
the audit trail + the daemon's current enforcement mode.

Requires an admin-scoped API key.

## vornikctl memory firewall evaluations

List recent firewall evaluations for a project

Page through memory_policy_evaluations rows, newest first.

Filter by decision class to surface a specific compliance pattern:

  vornikctl memory firewall evaluations --project p1 --decision block_role_not_permitted
  vornikctl memory firewall evaluations --project p1 --decision block_expired --since 2026-05-01
  vornikctl memory firewall evaluations --project p1 --decision allow --limit 200

```
vornikctl memory firewall evaluations [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--csv` | `false` | Stream RFC 4180 CSV instead of table (default 30-day window for compliance exports) |
| `--decision` |  | Filter by decision class (allow \| block_expired \| block_tenant_mismatch \| block_role_not_permitted \| block_purpose_not_allowed \| block_sensitivity_tier) |
| `--json` | `false` | Output JSON instead of table |
| `--project` |  | Project ID (required) |
| `--since` |  | Lower bound timestamp (YYYY-MM-DD or RFC3339); default last 7 days |
| `-n`, `--limit` | `50` | Maximum rows (1-500) |

## vornikctl memory firewall mode

Print the daemon's current firewall enforcement mode

```
vornikctl memory firewall mode [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |

## vornikctl memory firewall set-policy

Mutate per-chunk firewall policy (admin-only)

Edit one chunk's firewall policy. Only the flags you pass are
applied — others stay at their stored values. The policy_digest is
recomputed server-side; the response carries the new value so you
can verify the round-trip.

Examples:

  vornikctl memory firewall set-policy c1 --sensitivity restricted
  vornikctl memory firewall set-policy c1 --permitted-roles coder,analyst
  vornikctl memory firewall set-policy c1 --permitted-roles ''           # clear (deny-all)
  vornikctl memory firewall set-policy c1 --allowed-purposes operational,audit_review
  vornikctl memory firewall set-policy c1 --expires-at 2026-12-31T23:59:59Z
  vornikctl memory firewall set-policy c1 --tenant-id tenant-a

```
vornikctl memory firewall set-policy <chunk_id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--allowed-purposes` |  | Comma-separated list (operational\|training_data\|audit_review\|compliance_export); empty = deny-all |
| `--expires-at` |  | RFC3339 timestamp; empty = clear |
| `--json` | `false` | Output JSON instead of human-readable |
| `--permitted-roles` |  | Comma-separated list of allowed roles; empty = deny-all |
| `--sensitivity` |  | Sensitivity tier (public\|internal\|confidential\|restricted) |
| `--tenant-id` |  | Tenant ID (empty = clear) |

## vornikctl memory gist

Show the periodic LLM-free per-project term-frequency gist

Print the latest gist (top-N ranked terms by raw frequency over the
project's chunk corpus) produced by the consolidate worker. The worker
runs every ~10 minutes by default; a 404 means the loop hasn't fired
for this project yet.

```
vornikctl memory gist <projectID> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON instead of a table |

## vornikctl memory ned-calibrate

Measure the shared-scope NED resolver decision distribution over historical chat

Sample historical human chat turns (chat_audit_log.user_message), run the
SHIPPED shared-scope NED extract→resolve path (the same billed code the chat
`remember` tool uses) over the sample, and report the resolver decision
distribution — match / new / ambiguous / none (design §6.2.1, §7).

This is USABILITY calibration, not safety: the NED gate blocks every unresolved
detected person by construction regardless. This answers whether shared-scope
`remember` is USABLE — i.e. whether the normal case is blocked.

Sampling frame (§7):
  - stratified by project; >=100 turns per stratum where available
  - the dominant project is capped at 50% of the total sample (one personal
    project can hold ~95% of turns — an unstratified draw measures one person)
  - recent-only within --window
  - projects with <100 eligible turns are reported as a separate
    "insufficient_sample" bucket and are NOT screened or folded into the
    aggregate (review I4)

Cost: each screened turn is 1 extractor LLM call + (for person-bearing turns) a
resolver call, unless its match needs no model. The plan assumes that 70% need
none; that is an estimate, never measured. The measurement's own spend is BILLED
to task_llm_usage under source=chat_remember_ned (design D6.4).

Use --dry-run FIRST: it prints the sampling plan, per-stratum counts, and a
rough LLM-call estimate WITHOUT making a single LLM call, so cost is visible
before any spend.

The report is AGGREGATES ONLY — no chat content is ever printed.

Requires chat.provider=router with chat.router.bedrock.enabled=true (the KG
extractor/resolver models route to the bedrock sub-provider), and a postgres
database. AWS credentials must be present in the environment for the real run
(the systemd unit loads ~/.config/vornik/secrets/aws.env; a manual run must
source it).

Examples:
  vornikctl memory ned-calibrate --dry-run
  vornikctl memory ned-calibrate --dry-run --json
  vornikctl memory ned-calibrate --sample-size 800 --window 30d
  vornikctl memory ned-calibrate --sample-size 800 --window 30d --json

```
vornikctl memory ned-calibrate [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--dry-run` | `false` | Print the sampling plan + per-stratum counts + call estimate WITHOUT any LLM call |
| `--json` | `false` | Emit JSON instead of the human-readable report |
| `--min-per-stratum` | `100` | Minimum eligible turns for a project to be a stratum; below this it is reported as insufficient_sample |
| `--sample-size` | `800` | Target number of turns to screen across all eligible strata |
| `--seed` | `vornik-ned-calibration` | Deterministic sampling seed — the same seed draws the same turns (reproducible re-runs) |
| `--window` | `30d` | Recent-only window (e.g. 30d, 720h) — only turns newer than now-window are eligible |

## vornikctl memory prune-candidates

List chunks that haven't been retrieved in --since (auto-prune candidates)

Print chunk IDs that are indexed for --project but haven't appeared in
any memory_retrieval_audit row since now() - --since. These are the
candidates for the memory feedback loop's prune signal: chunks that
the corpus stores but nothing actually reads.

The command DOES NOT delete anything — it surfaces the list so an
operator can decide. To actually prune, follow up with project-side
tooling or 'vornikctl memory wipe' for the whole project.

Examples:
  vornikctl memory prune-candidates --project assistant
  vornikctl memory prune-candidates --project assistant --since 90d
  vornikctl memory prune-candidates --project assistant --json --limit 500

```
vornikctl memory prune-candidates [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON instead of a table |
| `--limit` | `100` | Max candidates to return |
| `--since` | `720h0m0s` | Retrieval lookback window (default 30d) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory prune-orphaned-entities

Delete knowledge-graph entities left behind by past deletions (dry-run by default)

Remove knowledge_entities that no chunk mentions any more.

WHY THESE EXIST. Deleting a memory chunk cascades entity_mentions by foreign
key and stops. knowledge_entities and knowledge_edges have no foreign key to
chunks at all, so every deletion that has ever run — retention pruning,
evictions, and Article 17 erasures before 2026-08-21 — left the entities and
edges derived from those chunks in place. Measured on production 2026-08-21:
3,795 stranded entities, 456 of type PERSON and 254 VENDOR, all carrying an
embedding and therefore all still reachable by semantic search.

Erasure now removes what it derives, but a prospective fix does not clean a
spill that already happened. This command is that cleanup.

WHY A COMMAND AND NOT A MIGRATION. A migration that deletes personal data
leaves no operator decision and no audit trail, and "the upgrade did it" is not
an answer to a regulator. So this is deliberate, previewable and audited:
--execute writes an admin_audit row naming the operator and the scope.

WHY NOT PART OF AN ERASURE. An erasure removes what THAT request derived. These
rows cannot be attributed to any request — some may predate mention tracking, or
have been created by the entity resolver without mentions — so sweeping them
under a subject's request would put a false claim in the audit trail.

Dry-run by DEFAULT. It deletes personal data, and the operator sees the count
and its composition before anything happens.

An entity of a person whose data is restricted (GDPR Art 18) is not counted and
stays, and so does every entity it has a relation to.

Deletes in batches. The row lock this needs is the same one an ingest takes to
record a mention, so locking a project's whole stranded population at once would
stall ingestion for the length of the run. Candidates another transaction holds
are skipped rather than waited on — a locked row is one something is actively
referencing — and a re-run picks up anything skipped. Partial progress is real
progress: a run that fails part-way still audits what it removed.

An entity is "stranded" only when NO surviving chunk reaches it — neither
through entity_mentions nor through a knowledge_edge citing a chunk that still
exists. The second route matters: the graph pipeline writes a mention only when
an extracted candidate carries a valid character span, so live entities can and
do exist with no mention row. Measured on production 2026-08-21, 522 of 3,796
mention-less entities were still reachable through a live edge.

Deleting an entity also removes its edges by foreign key cascade; the count is
reported.

Examples:
  vornikctl memory prune-orphaned-entities
  vornikctl memory prune-orphaned-entities --project assistant
  vornikctl memory prune-orphaned-entities --execute

```
vornikctl memory prune-orphaned-entities [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--execute` | `false` | actually delete; without it this is a read-only preview |
| `--project` |  | limit to one project (default: every project) |

## vornikctl memory purge-producer-failed

Retro-clean RAG chunks produced by failed/cancelled executions

Hard-evict every memory chunk whose PRODUCING EXECUTION ended
unsuccessfully (FAILED or CANCELLED). This is the retro-clean half of the
RAG-ingest producer-success gate (LLD 2026-07-12-rag-ingest-producer-success-
gate §5): the gate stops NEW failed-task outputs from being ingested; this
command removes the PRE-GATE garbage already in the store — e.g. the
2026-07-12 person-dossier incident where a failed research task's wrong-people
candidates were ingested and now surface on recall as if they were findings.

Candidate selection joins chunks → artifacts → executions and filters on
executions.status IN ('FAILED','CANCELLED'), so:
  - a task's failed-execution chunks ARE selected;
  - a task's successfully-retried (COMPLETED) execution's chunks are NOT;
  - companion notes / uploaded docs (empty task_id) are never selected;
  - a chunk that a person's restriction covers (GDPR Art 18) is NOT selected.

Deletion reuses the audited hard-evict path (per-chunk memory_eviction_audit
tombstone). It is DESTRUCTIVE and IRREVERSIBLE — restore needs a DB restore.

Safety flow (stricter than a single --confirm, because this is a bulk op):
  1. Run --dry-run first: prints the candidate chunk IDs + count.
  2. Re-run with --confirm --expect-count=N, where N is the dry-run count.
     A mismatch (the set changed between runs) aborts without deleting.

Examples:
  vornikctl memory purge-producer-failed --project assistant --dry-run
  vornikctl memory purge-producer-failed --project assistant --confirm --expect-count 17

```
vornikctl memory purge-producer-failed [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--confirm` | `false` | REQUIRED (with --expect-count) to actually delete |
| `--dry-run` | `false` | List candidate chunk IDs + count without deleting |
| `--expect-count` | `-1` | The count from your --dry-run; a mismatch aborts (bulk-op safety) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory reassign

Move memory chunks from one project to another

Move all project_memory_chunks rows from --from to --to in a single
transaction, handling the (project_id, content_hash) unique constraint by
dropping source rows whose hashes already exist at the destination. A
duplicate that a person's restriction covers (GDPR Art 18) is not dropped: it
stays in --from.

--to must be a project of this installation; --allow-unknown takes one whose
file is not there yet. The move writes one row to the admin audit log.

Example:
  vornikctl memory reassign --from old-project --to new-project
  vornikctl memory reassign --from old-project --to new-project --dry-run

Use --dry-run first to see counts without making changes.

```
vornikctl memory reassign [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--allow-unknown` | `false` | Move to a project that has no file on this installation yet |
| `--dry-run` | `false` | Report what would change without writing |
| `--from` |  | source project ID (required) |
| `--to` |  | destination project ID (required) |

## vornikctl memory recheck-urls

HEAD-ping every URL in a project's memory chunks and flag dead ones

Walk project_memory_chunks for --project, extract URLs from each chunk's
content, and issue a short-timeout HEAD against every URL. Chunks whose URLs
are all dead are flagged (is_alive=false); chunks with at least one alive URL
are confirmed (is_alive=true). Dead URLs stay indexed — they're just flagged
so consuming agents (researcher, dispatcher) can prefer live hits and warn
when only dead ones survive.

The command is the operator-actionable MVP for URL liveness. A periodic
auto-worker that runs this on a schedule is a follow-up; for now operators
run this on demand when a recent E2E shows agents pulling stale URLs.

Examples:
  vornikctl memory recheck-urls --project assistant
  vornikctl memory recheck-urls --project assistant --limit 100
  vornikctl memory recheck-urls --project assistant --timeout 3s --json

```
vornikctl memory recheck-urls [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON summary instead of human-readable output |
| `--limit` | `0` | Max chunks to check (0 = all) |
| `--timeout` | `5s` | Per-URL HEAD timeout (default 5s) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory reclassify

Re-derive content_class for unclassified chunks

Walk every chunk in --project whose content_class is 'unclassified'
(or empty) and re-derive the class.

Default (deterministic): apply ClassifyByRole to each chunk's
producer_role. Chunks whose producer_role is empty or maps to
ClassUnclassified are left alone.

--use-llm: chunks the deterministic pass leaves unclassified are
sent to the LLM classifier (POST /api/v1/memory/reclassify-llm).
Requires the daemon to be running with memory.classifier.enabled=true
in config. Costs one LLM call per chunk; the CLI loops batches
until the queue drains.

--llm-only: SKIP the deterministic pass entirely. Useful when an
operator has manually reset chunks to 'unclassified' specifically
to force LLM reclassification — without this flag the deterministic
pass would immediately re-stamp them based on producer_role, leaving
nothing for the LLM to see. Implies --use-llm. Requires the daemon.

The deterministic mapping is the canonical Phase-2 table
(researcher → research, analyst → spec, reviewer → decision,
coder/etc. → commit_msg, tester/etc. → diagnostic, lead → spec,
vision → external_fetch, strategist → spec, risk-officer → decision,
executor → commit_msg).

Examples:
  vornikctl memory reclassify --project assistant --dry-run
  vornikctl memory reclassify --project assistant
  vornikctl memory reclassify --project assistant --use-llm
  vornikctl memory reclassify --project assistant --llm-only
  vornikctl memory reclassify --project assistant --use-llm --batch-size 5
  vornikctl memory reclassify --project assistant --json

```
vornikctl memory reclassify [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--batch-size` | `10` | Chunks per LLM batch when --use-llm is set (1-50) |
| `--dry-run` | `false` | Report what would change without writing |
| `--json` | `false` | Emit JSON summary instead of human-readable output |
| `--llm-only` | `false` | Skip the deterministic pass; send every unclassified chunk straight to the LLM classifier. Implies --use-llm. |
| `--use-llm` | `false` | After the deterministic pass, send remaining unclassified chunks to the LLM classifier |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory reembed

Re-enqueue every chunk in a project for embedding

Push every chunk in --project back onto memory_embed_queue so the
worker re-embeds them with the currently-configured model + dimension.
Use after upgrading the embedding model or changing
memory.embedding_dimension in vornik.yaml.

The command only inserts queue rows — it doesn't touch existing
embeddings; the worker overwrites those one batch at a time. Safe to
interrupt and re-run; queued rows for chunks that already came around
are skipped via ON CONFLICT.

By default the command stays attached after enqueueing and reports
progress every few seconds until the queue drains. Pass --no-watch
to detach immediately (e.g. for use inside scripts where you want
the parent process to handle the polling).

Examples:
  vornikctl memory reembed --project assistant
  vornikctl memory reembed --project assistant --no-watch
  vornikctl memory reembed --project assistant --interval 1s
  vornikctl memory reembed --project assistant --json

```
vornikctl memory reembed [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--interval` | `3s` | Progress poll interval (with --watch) |
| `--json` | `false` | Emit machine-readable JSON summary (implies --no-watch) |
| `--no-watch` | `false` | Detach after enqueueing instead of polling for progress |
| `--only-missing` | `false` | Enqueue ONLY chunks that have no embedding yet, instead of the whole project. Use this to repair gaps (a restart can leave chunks unembedded with an empty queue); use the default after changing the embedding model or dimension, when every vector must genuinely be recomputed. |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory regraph

Re-flag chunks with zero edges (or quarantined chunks) so the KG worker reprocesses them

Re-flag every chunk in --project that produced zero published
edges, so the daemon's KG extraction worker picks them up on its next
tick and re-runs the four-stage pipeline (extractor → resolver →
relationship → validator) with whatever logic is currently shipping.

Use after a KG-pipeline fix to make existing isolated entities benefit
from the change. Without this, the fix only helps NEW chunks.

Idempotent: re-running against the same project re-flags the same
chunk set minus any that the latest pass DID manage to extract edges
from. --dry-run reports the candidate count without writing.

--quarantined selects a different set: only QUARANTINED chunks (the
worker gave up after its failure bound, graph_extraction_attempts > 0
with the flag cleared), and re-flags them with the attempt counter
reset to 0, so each gets a full set of attempts under the current
code. --error-contains narrows to chunks whose last recorded error
contains the given text (literal, case-sensitive). --project is
optional here; without it every project is examined, which needs a
key that is not project-scoped. The report lists, per project, the
quarantined chunks examined, the ones matched and the ones
re-flagged. A chunk that is not quarantined is never touched.

Examples:
  vornikctl memory regraph --project assistant --dry-run
  vornikctl memory regraph --project assistant
  vornikctl memory regraph --project assistant --json
  vornikctl memory regraph --quarantined --error-contains "invalid byte sequence" --dry-run
  vornikctl memory regraph --quarantined --error-contains "invalid byte sequence"

```
vornikctl memory regraph [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--dry-run` | `false` | Report candidate count without writing |
| `--error-contains` |  | With --quarantined: only chunks whose last error contains this text (literal, case-sensitive) |
| `--json` | `false` | Emit JSON summary instead of human-readable output |
| `--quarantined` | `false` | Re-flag only quarantined chunks, resetting their attempt counter (all projects unless --project) |
| `-p`, `--project` |  | Project ID (required, except with --quarantined) |

## vornikctl memory reverify-delegated

Re-verify companion-delegated chunks by provenance; de-verify the rest (dry run by default)

Chunks an agent role wrote in a companion-delegated task were stamped
verified by role-of-record before the provenance check (October 2026). This verb
re-verifies each such artifact by provenance (its stored bytes are the blob
at an eligible path on origin's default branch in the project's own clone)
and de-verifies the rest. The default branch is the project's
workspace.refresh_branch when set, checked against the clone's origin/HEAD,
else origin/HEAD.

A dry run by default: it prints the denominator (every artifact and chunk
examined), how many are left alone (not companion-delegated), verified and
de-verified (split by reason), and a content sample with what it measures.

--apply (with --reason) writes everything as ONE audited event; the prior
state of every changed chunk is kept, and --restore <event-id> puts it back
where nothing has changed it since. Before verifying it force-fetches the
clone's tracking ref of that branch from origin (--no-fetch skips it), so a
tracking ref pushed before the push guard existed is reset.

Always runs against the configured database. Run the dry run first.

```
vornikctl memory reverify-delegated [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--accept-unverifiable` | `false` | Apply although the clone or its fetch failed (every companion-delegated chunk is de-verified) |
| `--actor` |  | Who runs it (default: the OS user) |
| `--allow-self-certified` | `false` | Let --restore reinstate role-of-record stamps (the count is recorded on the restore event) |
| `--apply` | `false` | Write the plan (or the restore); without it this is a dry run |
| `--no-fetch` | `false` | Do not fetch the default branch into the clone first: verify against the tracking ref as it stands |
| `--reason` |  | Why (required with --apply); recorded on the event |
| `--restore` |  | Restore the prior state an earlier --apply event changed |
| `--sample` | `20` | Chunks per outcome in the content sample |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory rollback

Roll back the corpus to a prior snapshot

Atomically deactivate every epoch newer than --to and re-activate every
epoch up to and including --to for the given project. Default is preview;
pass --apply to execute. Records the action in corpus_rollbacks.

Example:
  vornikctl memory rollback --project assistant --to epoch_xxx
  vornikctl memory rollback --project assistant --to epoch_xxx --apply

Use the epoch listing first to pick a target:
  vornikctl memory epochs --project assistant

```
vornikctl memory rollback [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--apply` | `false` | Actually perform the rollback (default: dry-run) |
| `--project` |  | Project ID (required) |
| `--reason` |  | Optional rollback reason |
| `--to` |  | Target epoch ID (required) |

## vornikctl memory scope

Inspect and bulk-edit the per-chunk repo scope

Two subcommands for managing the per-chunk repo-scope tag. The
scope partitions a single project's RAG so one operator's many repos
don't cross-pollute each other's recall results.

  list   — distinct scopes + chunk counts (the namespace inventory)
  retag  — bulk update chunks from one scope (or NULL) to another

The chunk-side semantics are:
  NULL        = uncategorized (untagged chunks; visible under
                 every scoped recall during the transition window)
  "*"         = cross-cutting (surfaces in every scoped recall)
  any string  = repo token (typically a git remote, e.g.
                 "github.com/acme/myrepo")

## vornikctl memory scope list

List distinct repo_scope values in a project, with chunk counts

```
vornikctl memory scope list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Emit JSON instead of a table |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory scope retag

Bulk-promote chunks from one scope to another

Update the repo scope on every chunk in a project that matches the
selectors. Typical use is bulk-promoting a backlog of untagged chunks:

  # Tag every uncategorized chunk in a project as a given repo:
  vornikctl memory scope retag -p my-project --to=github.com/acme/myrepo

  # Fix a typo across a previously-scoped batch:
  vornikctl memory scope retag -p my-project --from=github.com/acme/old-repo --to=github.com/acme/myrepo

  # Narrow with a source_name LIKE filter (only re-tag a subset):
  vornikctl memory scope retag -p my-project \
      --from=                   \
      --to=github.com/acme/myrepo \
      --source-name-like='docs-%'

Defaults: --from is empty (NULL / uncategorized chunks). Pass --from=X
to migrate a specific scope; pass --source-name-like to narrow.

Always runs against the live daemon's chunk store.
Use --dry-run to preview row counts before commit. The change writes one row
to the admin audit log.

```
vornikctl memory scope retag [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--dry-run` | `false` | Show affected count without writing |
| `--from` |  | Source scope to promote from. Empty / unset = NULL (uncategorized chunks). Pass '*' to retag cross-cutting chunks. |
| `--source-name-like` |  | Optional source_name SQL LIKE pattern to narrow which chunks get retagged (e.g. 'lld-%'). |
| `--to` |  | Target scope to stamp on matched chunks (required). '*' = cross-cutting; '' is rejected (would un-tag). |
| `--yes` | `false` | Skip the interactive confirmation prompt |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory search

Search project memory (RAG index)

Query a project's hybrid RAG index and print the top matches. Wraps
GET /api/v1/projects/{project}/memory/search. Useful for verifying what
the researcher role is actually retrieving before you pin a behaviour
down in prompts.

```
vornikctl memory search [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | JSON output instead of the short-form table |
| `-n`, `--limit` | `10` | Max results (1-50) |
| `-p`, `--project` |  | Project ID (required) |
| `-q`, `--query` |  | Search query (required) |

## vornikctl memory stats

Show per-project RAG chunk counts and embedding coverage

Report total chunks, embedded chunks, and embed-queue depth for every
project (or one, with --project). Embedding coverage = embedded/total;
100% means the embed worker has caught up. A non-zero queue depth with
100% coverage means the worker is about to re-embed something (e.g.
after a model change).

```
vornikctl memory stats [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | JSON output |
| `-p`, `--project` |  | Show only this project (default: all) |

## vornikctl memory supersede-legacy-documents

Retire bare-name document chunks that a path-identity re-ingest has replaced

Documents uploaded before document paths existed carry only a bare file
name, so re-ingesting them never superseded the earlier versions. For each
bare name in the scope, this verb looks the name up in the checkout at --root:

  exactly one tracked file, and that path has a live re-ingest  -> superseded
  two or more tracked files with the name (e.g. index.md)       -> left alone
  no tracked file with the name                                 -> left alone
  one file, but not yet re-ingested under its path              -> left alone
  the path version predates whole-version ingest                -> left alone
                                                                   (re-ingest first)
  a file at the repository root (its name is its path)          -> older uploads
                                                                   superseded, the
                                                                   newest kept

Re-ingest the documents with a current companion plugin first, then run this.
A dry run by default: it prints, per name, the surviving upload and the chunks
it would retire per ingest date. Nothing is written without --apply. The
retirement records no epoch, so a corpus rollback does not restore it.

Always runs against the live daemon's chunk store.

```
vornikctl memory supersede-legacy-documents [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--allow-scope-mismatch` | `false` | Run although --scope is not the scope the checkout at --root resolves to (a pinned or retagged scope) |
| `--apply` | `false` | Write the plan; without it this is a dry run |
| `--root` |  | A path inside the checkout the documents come from (required) |
| `--scope` |  | Repo scope the documents were ingested under (required) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory supersede-missing-documents

Retire path-identity document chunks whose file is no longer in the checkout

Re-ingesting a document under the same path supersedes its earlier versions,
but nothing retires a document whose file was deleted or moved. For each
path document in the scope, this verb looks the path up in the checkout at
--root (tracked files plus untracked files git does not ignore):

  the path is in the checkout   -> left alone
  the path is not in it         -> retired

A missing row also lists, for information, tracked files with the same base
name that have a live version ("moved to?"); no decision uses it. Re-ingest
moved documents under their new path first, or recall loses them until you do.

The checkout must be on the remote's default branch (--allow-branch to
override), and its scope must be --scope. A dry run by default: nothing is
written without --apply. Under --apply a path re-ingested since the plan is
skipped. The retirement records no epoch, so a corpus rollback does not
restore it.

Always runs against the live daemon's chunk store.

```
vornikctl memory supersede-missing-documents [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--allow-branch` | `false` | Run although the checkout is not on the remote's default branch |
| `--allow-scope-mismatch` | `false` | Run although --scope is not the scope the checkout at --root resolves to (a pinned or retagged scope) |
| `--apply` | `false` | Write the plan; without it this is a dry run |
| `--root` |  | A path inside the checkout the documents come from (required) |
| `--scope` |  | Repo scope the documents were ingested under (required) |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl memory wipe

Delete every memory artifact for one project

Wipe one project's memory state in a single transaction:

  - project_memory_chunks            (chunk content + embeddings)
  - memory_embed_queue / dlq         (cascade from chunks)
  - knowledge_entities / edges       (KG nodes + relationships, project-scoped)
  - entity_mentions                  (cascade from entities + chunks)
  - project_memory_quarantine        (rejected chunks; --keep-quarantine to preserve)
  - project_ingest_queue             (pending ingest items)
  - corpus_epochs / corpus_epochs_active (snapshot history)
  - memory_retrieval_audit           (search history; --keep-audit to preserve)

If records are under a restriction (GDPR Art 18), nothing is deleted and
the command says how many there are; --confirm-restricted deletes them too.

The wipe writes one row to the admin audit log: who ran it, how many rows
went, and whether restricted records were confirmed.

This is irreversible. Use --dry-run first to see counts, then run
without it (you'll get a confirmation prompt unless --yes is set).

Examples:
  vornikctl memory wipe --project assistant --dry-run
  vornikctl memory wipe --project assistant
  vornikctl memory wipe --project assistant --yes --keep-quarantine

What it does NOT touch:
  - tasks, executions, artifacts (use those tools separately)
  - chunks already reassigned to other projects (only filters by project_id)
  - Source files on disk (this is purely a DB wipe)

```
vornikctl memory wipe [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--confirm-restricted` | `false` | Also delete records under a restriction (GDPR Art 18) |
| `--dry-run` | `false` | Show counts without deleting |
| `--keep-audit` | `false` | Preserve memory_retrieval_audit rows |
| `--keep-graph` | `false` | Preserve knowledge_entities / edges / mentions |
| `--keep-quarantine` | `false` | Preserve project_memory_quarantine rows |
| `--yes` | `false` | Skip confirmation prompt |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl mission

Start and steer missions: long work with a goal, done in many turns

A mission is a stored conversation that events wake up: a task it started
ended, a time it chose was reached, or you wrote to it. It works through tasks
of its project and asks you when it cannot go on. Only you end it.

Missions are off unless the daemon has missions.enabled: true. The commands
need an operator's key.

Stop every mission before you turn missions off, and wait until mission show
lists no open task. Turning them off ends neither a mission nor its tasks, and
the commands do not work while they are off.

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Print the daemon's answer as JSON |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl mission edit

Change a mission's charter, model, daily token limit or the messages it sends you

Change what a mission works by. Give at least one of the flags; the rest
stays as it is. The charter is replaced whole: mission show prints the present
one.

The change takes effect at the next turn, which runs within 10 seconds unless
the mission is paused. It also ends a sleep at the daily limit. The admin audit
keeps the old and the new values.

--reports says how you get what the mission reports without waiting for an
answer: each at once, daily for one summary after 06:00 UTC, none for no
message. Every report also stands on the mission's page and in mission show.
--needs-you, --job-results and --status-notices switch the other messages on or
off: questions and what else waits for you, one line when a job ends, and its
sleep at a limit. With --needs-you off, questions stand only in the console.
Changing only these holds at once, for what comes after, and does not wake the
mission.

```
vornikctl mission edit <mission-id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--charter-file` |  | Read the new charter from this file; - reads standard input |
| `--daily-tokens` | `0` | The new limit of tokens a day |
| `--job-results` |  | on or off: one line when a job ends or fails (a new mission: off) |
| `--model` |  | The new model, from the daemon's model catalogue; empty means the model chat uses |
| `--needs-you` |  | on or off: message you when it asks, a job waits for you or it cannot go on (a new mission: on) |
| `--reports` |  | How its reports reach you: each (at once), daily (one summary) or none |
| `--status-notices` |  | on or off: when it sleeps at a limit and goes on (a new mission: off) |

## vornikctl mission list

List a project's missions

```
vornikctl mission list
```

## vornikctl mission pause

Pause a mission; its open tasks finish

Pause a mission. A running turn stops and stores nothing more; open tasks finish, and their results wait for the resume.

```
vornikctl mission pause <mission-id>
```

## vornikctl mission resume

Resume a paused mission

Resume a paused mission. It runs one turn over everything that happened meanwhile.

```
vornikctl mission resume <mission-id>
```

## vornikctl mission say

Write to a mission: an answer, a change of course, a question

```
vornikctl mission say <mission-id> <text>
```

## vornikctl mission show

Show a mission: what it waits for, its open tasks, use today, last messages

```
vornikctl mission show <mission-id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-n`, `--messages` | `10` | How many of the last messages to print (at most 50) |

## vornikctl mission start

Start a mission with a charter: its goal, limits and checkpoints

Start a mission. The charter says, in your words, what the mission is for,
what it must not do and when it has to ask you. At most 8,000 characters. Give
it as the argument, or as a file with --charter-file (- reads standard input).

Or begin with a ready-made one: mission starters lists them with their
questions. Name it with --from and answer with --set question=answer. --print
shows the finished charter and starts nothing, so you can edit it first.

Without --model the mission uses the model chat uses. When its model is not
available, no other model takes its place: the turn is tried again later, and
after 3 failures in a row the mission waits for you.

It sends you questions and what else needs you, and nothing more. --reports,
--job-results and --status-notices switch the other messages on. What is not
sent stands on the mission's page.

```
vornikctl mission start [charter] [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--charter-file` |  | Read the charter from this file; - reads standard input |
| `--daily-tokens` | `0` | Tokens a day for the mission and all tasks below it (default: 5000000) |
| `--from` |  | Begin with this ready-made starting point (mission starters lists them) |
| `--job-results` |  | on or off: one line when a job ends or fails (a new mission: off) |
| `--model` |  | The mission's model, from the daemon's model catalogue (default: the model chat uses) |
| `--needs-you` |  | on or off: message you when it asks, a job waits for you or it cannot go on (a new mission: on) |
| `--print` | `false` | With --from: print the finished charter and start nothing |
| `--reports` |  | How its reports reach you: each (at once), daily (one summary) or none (the default) |
| `--set` | `[]` | An answer for --from, as question=answer; repeat it for each question |
| `--status-notices` |  | on or off: when it sleeps at a limit and goes on (a new mission: off) |
| `--workflow` |  | The workflow that --from uses for its jobs (default: the first that mission starters names) |

## vornikctl mission starters

List the ready-made starting points for a mission, and what the project lacks for each

```
vornikctl mission starters
```

## vornikctl mission stop

Stop a mission for good and cancel its open tasks

Stop a mission for good. A running turn stops and every open task of the mission is cancelled, also tasks started by its tasks. A stopped mission cannot be resumed.

```
vornikctl mission stop <mission-id>
```

## vornikctl mission untaint

Vouch for the outside text a mission has read

A mission remembers which outside sources it and its tasks have read; mission
show lists them. Every task it creates starts with that list, so where taint
review is enforced, the task's writes to outside services wait for a person.

untaint clears the list: you say the text is harmless. Tasks that exist keep
their copy, and reading a source again puts it back. The text stays in the
mission's conversation. The clear is recorded in the admin audit.

```
vornikctl mission untaint <mission-id>
```

## vornikctl models

Discover and inspect chat-provider models

List models served by each enabled chat sub-provider.

The daemon walks every enabled chat sub-provider that supports
discovery (HTTP gateway, Vertex, claude/codex subscriptions, claude/codex
CLIs) and aggregates the results. Each row is crosswalked against
configs/pricing.yaml so you can see at a glance which models have
explicit cost entries — those without will accrue spend at the
configured 'default' rate (or zero) until pricing.yaml is updated.

Sources:
  live   — fetched from the provider's /v1/models endpoint
  static — curated list (Claude / Codex OAuth surfaces don't expose
           a public model list, so the daemon ships a hardcoded one)

## vornikctl models list

List discoverable models across all chat sub-providers

```
vornikctl models list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |
| `--provider` |  | Filter to one sub-provider (e.g. vertex, http, claude-subscription) |
| `--unpriced` | `false` | Only show models without a pricing.yaml entry |

## vornikctl models profile

List or apply a provider profile that maps model tiers to models

A provider profile maps the model tiers shipped roles name (trivial,
standard, complex, coding, vision) to one provider's model IDs. Applying it
writes runtime.agent_llm.tiers and runtime.agent_llm.roles in config.yaml;
after that they are your instance's config. A tier with no mapping runs on
the setup model.

## vornikctl models profile apply

Show (or, with --apply, write) a provider profile's tier mappings

```
vornikctl models profile apply <name> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--apply` | `false` | Write the mappings (default: dry run) |
| `--force` | `false` | Write without checking that each model answers (audited) |

## vornikctl models profile list

List the shipped provider profiles

```
vornikctl models profile list
```

## vornikctl models tiers

Show each role's model tier and the model it resolves to

```
vornikctl models tiers
```

## vornikctl package

Install, list and uninstall Vornik extension packages

A package is a manifest plus a payload tree — workflows and roles in
this release — that an operator can hand someone and install in one step.

It is NOT a marketplace and NOT a plugin API: nothing here loads code,
and every contribution is data the daemon already knows how to validate.
Trust is the operator's, exactly as it is for a workflow YAML today.

| Flag | Default | Description |
|---|---|---|
| `--configs-dir` |  | Deployed configs directory (default: VORNIK_CONFIGS_DIR or ~/.config/vornik/configs) |

## vornikctl package install

Install a package into the deployed configs tree

Validate a package, write its contributions into the DEPLOYED configs
tree, and record provenance for each one with its content hash.

A conflict is a refusal, not a merge: two packages contributing the same
workflow id is an operator decision, not something an installer resolves
by ordering. Every conflict is reported in one pass.

The daemon picks the new config up on its next reload.

```
vornikctl package install <dir-or-tarball> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--dry-run` | `false` | Print the would-be writes without touching disk or the provenance store |

## vornikctl package list

List installed packages and what each contributed

```
vornikctl package list
```

## vornikctl package uninstall

Remove a package's contributions

Remove every row a package installed, provided each is still
byte-for-byte what the package wrote.

A file the operator EDITED stops the uninstall and is named: an operator
who tuned a contributed workflow must not lose the tuning to a package
lifecycle. A file the operator DELETED is not an error — its provenance
row is simply cleared.

```
vornikctl package uninstall <package>
```

## vornikctl package upgrade

Upgrade an installed package to the version in an archive

Replace an installed package's contributions with the version in an
archive, deciding per file:

  unedited                  replaced with the new version (or kept if identical)
  already the new version   adopted
  dropped by the new version removed if unedited
  new in this version       added, with install's conflict checks

Provenance records each file's hash at install, not its content, so an
upgrade cannot merge: a contribution you EDITED or DELETED refuses the whole
upgrade, naming every file. Restore it (or copy your tuning aside), upgrade,
then reapply.

The daemon picks the new config up on its next reload.

```
vornikctl package upgrade <dir-or-tarball> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--dry-run` | `false` | Print the plan without touching disk or the provenance store |

## vornikctl pair-device

Pair a phone as an approver device (prints a one-time code)

Print a one-time code (8 characters, 10 minutes, single use) to pair a phone
as an approver device. Open the printed address on the phone and enter the
code.

Only an approver device can approve what an agent asks Vornik to do, or enter
a credential for it. The first device is paired by the code alone; once a
device exists, a new one must also be approved on an existing device.

```
vornikctl pair-device [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--label` |  | A name for the device (1 to 40 characters), shown in approvals and alerts (default: "Phone paired <date time>") |

## vornikctl project

Inspect projects loaded by the daemon

## vornikctl project archive

Archive a project (schedule it for deletion after a grace window)

Flip a project's lifecycle to archived. The daemon stops
dispatching new work for the project immediately. After the
grace window elapses the archive-sweeper hard-deletes the
project YAML, every project-scoped DB row, and every artifact
blob on disk. While a person's restriction (GDPR Art 18) covers
records in the project, it deletes nothing and waits.

Unarchive any time during the grace window to restore the
project. Default grace is 7 days.

Needs an administrator's key; a project's own key is refused.

```
vornikctl project archive <projectId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--grace` | `7d` | Grace window before deletion (e.g. 1d, 7d, 30d, 90d, 12h) |
| `--json` | `false` | Output JSON instead of human-readable |
| `--reason` |  | Optional operator-visible reason recorded in the YAML |

## vornikctl project delete-now

Skip the grace window — wipe an archived project on the next sweeper tick

Rewind the scheduledDeleteAt timestamp to ~now and kick the
archive-sweeper. The project's YAML, DB rows, and artifact
blobs are wiped within seconds.

The command waits (up to 20s) for the sweeper's outcome: it
prints "Deleted" when the wipe finished, exits non-zero with
the error when it failed (the project stays archived and is
retried on the next tick), and says the wipe is still running
when no outcome arrived in time. When the project was removed
but some artifact files could not be deleted, it says so and
exits 3 (the residue is audited as project.delete.partial).

When a person's restriction (GDPR Art 18) covers records in the
project, nothing is deleted: the command says how many people
and records, and exits 1. --confirm-restricted deletes them too;
the audit log records who confirmed.

Requires the project to be archived first (use 'project
archive' if it isn't). Cannot be undone.

Needs an administrator's key; a project's own key is refused.

```
vornikctl project delete-now <projectId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--confirm-restricted` | `false` | Also delete records under a restriction (GDPR Art 18) |
| `--json` | `false` | Output JSON instead of human-readable |
| `--yes` | `false` | Do not ask for confirmation at a terminal |

## vornikctl project list

List projects the daemon is serving

```
vornikctl project list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |

## vornikctl project show

Show one project's full config

```
vornikctl project show <projectId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |

## vornikctl project unarchive

Restore an archived project to active

Clear the lifecycle block on a previously-archived project.
The grace window resets, new tasks can dispatch again, and the
sweeper stops tracking the project for deletion.

Needs an administrator's key; a project's own key is refused.

```
vornikctl project unarchive <projectId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |

## vornikctl reminders

Inspect / cancel scheduled reminders

List and cancel rows in the dispatcher_reminders ledger.

Reminders are created by the dispatcher's set_reminder tool when an
operator asks the bot for one in chat. This CLI exists for terminal-
only operators (no chat session) and for cleaning up stuck rows.

Calls are served by the daemon's /api/v1/reminders endpoints.

Two kinds:
  text  (default) — deliver the stored content verbatim.
  task  — at fire time, run the content as a task prompt in a project
          and deliver that task's outcome instead of static text
          ("scheduled updates" — a daily digest, a weekly plan, a
          recurring report). The KIND column in 'list'/'show'
          distinguishes the two; a task-kind row also shows the
          last task it spawned.

Task-kind reminders are created from chat (set_reminder with
kind="task", plus cron and project) — this CLI's 'schedule' command
only produces text-kind reminders via the natural-language parser.
Once created, task-kind rows are inspected, paused, resumed, and
cancelled here exactly like text-kind ones.

Limits: at most 20 concurrent task-kind reminders per operator
(override VORNIK_REMINDERS_MAX_TASK_PER_OPERATOR), and each spawned task
runs as a "research" task type (override VORNIK_REMINDERS_TASK_TYPE).
A row stuck in 'firing' past a grace window (default 15m, override
VORNIK_REMINDERS_FIRING_GRACE) — e.g. a crash between lease and task
creation, or between send and finalize — is reclaimed automatically by
a background sweep.

Pause/resume works the same from three places: chat (the
pause_reminder / resume_reminder tools), this CLI ('reminders
pause' / 'reminders resume'), and the web UI's reminders table —
all three drive the same daemon state machine, so pausing from one
surface is immediately visible from the others.

## vornikctl reminders cancel

Cancel a pending reminder

Flip a pending or firing dispatcher_reminders row to status=cancelled.
The heartbeat will skip it on subsequent ticks.

Idempotent: cancelling an already-terminal row is a no-op.

```
vornikctl reminders cancel <id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |

## vornikctl reminders delete

Physically remove a reminder row

Delete the dispatcher_reminders row entirely. Distinct from
'cancel' which preserves the row for audit. Intended for operator
cleanup of stale rows — e.g. reminders that survived a project
deletion (B-12), recurring rules gone awry, test data lingering.

The row is gone after this and cannot be restored; the audit log keeps
a copy of what it said. Use 'cancel' instead if you want the row
preserved.

Returns 404 if the id doesn't exist; idempotent for scripts that
need to ignore "already gone".

```
vornikctl reminders delete <id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |
| `--yes` | `false` | Skip the y/N confirmation prompt |

## vornikctl reminders list

List reminders (filterable by status, operator, project)

Show rows from the dispatcher_reminders ledger, fire-time ascending.

Filters compose with AND. Default limit 50; max 500.

Common queries:
  vornikctl reminders list --status pending
  vornikctl reminders list --status pending --project assistant
  vornikctl reminders list --operator telegram:42 --status fired

```
vornikctl reminders list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of table |
| `--operator` |  | Filter by operator id (e.g. 'telegram:42') |
| `--project` |  | Filter by project id |
| `--status` |  | Filter by status (pending\|paused\|firing\|awaiting_task\|fired\|cancelled\|expired) |
| `-n`, `--limit` | `50` | Maximum rows to return (1-500) |

## vornikctl reminders pause

Mute a pending reminder

Flip a pending dispatcher_reminders row to status=paused.
The heartbeat skips paused rows; use 'resume' to re-arm.

Refuses rows that aren't pending (firing, awaiting_task, already
terminal) — the daemon returns a 409 in that case.

```
vornikctl reminders pause <id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |

## vornikctl reminders resume

Re-arm a paused reminder

Flip a paused dispatcher_reminders row back to status=pending,
recomputing fire_at from the row's cron expression relative to now.

A one-shot reminder keeps its own time. It cannot be resumed after that
time has passed.

```
vornikctl reminders resume <id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |

## vornikctl reminders schedule

Create a one-shot or recurring reminder from natural language

Parse free-form text into a reminder via the daemon's
natural-language parser, confirm, and commit. Supports both
one-shot ("tomorrow at 9") and recurring ("every Monday at 9am")
schedules; recurring rows carry a 5-field POSIX cron expression
and the heartbeat re-arms them after every fire.

Examples:
  vornikctl reminders schedule "remind me in 3 hours to check the deploy" \
      --operator telegram:42 --channel telegram --channel-ref 42
  vornikctl reminders schedule "every Monday at 9am send the news digest" \
      --operator telegram:42 --channel telegram --channel-ref 42
  vornikctl reminders schedule "every weekday morning until June 1 send a tick" \
      --operator webchat:abc --channel webchat --channel-ref abc \
      --timezone Europe/Prague

By default the CLI prints the parsed reminder, asks for y/N confirmation,
then commits. Pass --yes to skip the prompt (scripted use).

The limits are the same as in chat: 50 pending reminders per operator, at
most 365 days ahead for a one-shot reminder, at most 2000 characters.

With an API key that is limited to projects, --project is required, and the
operator and the chat must be known together in that project: the operator
has chatted with Vornik there. An administrator's key has no such limit.

This command always creates a text-kind reminder (static content,
delivered verbatim). For a task-kind "scheduled update" — one that
runs a task on a cadence and delivers its outcome — ask the bot in
chat instead (set_reminder with kind="task").

```
vornikctl reminders schedule <natural-language text> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--channel-ref` |  | Channel-specific delivery ref (chat_id, thread, message-id) — required |
| `--channel` |  | Delivery channel kind (telegram\|slack\|email\|webchat\|github) — required |
| `--json` | `false` | Output JSON instead of human-readable |
| `--operator` |  | Operator id (e.g. telegram:42) — required |
| `--project` |  | Project id (required for a key limited to projects) |
| `--timezone` |  | Operator timezone (IANA, e.g. Europe/Prague). Defaults to UTC. |
| `--yes` | `false` | Skip the y/N confirmation prompt |

## vornikctl reminders show

Show a single reminder by id

```
vornikctl reminders show <id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output JSON instead of human-readable |

## vornikctl restore

Restore a vornik deployment from a backup archive

Restore the database, artifacts directory, project workspaces and,
from a --restorable archive, the secrets/ directory. The archived config
file and configs/ are not applied. The daemon MUST NOT be running. Refuses to
run unless --force is set.

Requires psql on PATH, version 13.22, 14.19, 15.14, 16.10, 17.6 or later. An
older psql would run shell commands that somebody put into the archive, so it
is refused and nothing changes.

An archive that is damaged or comes from a newer version is refused, and
nothing changes. So is one whose dump runs a program on the database server or
adds an extension that vornik does not use and the database does not have. The
archive's SQL runs with the rights of the daemon's database role: when that is a
superuser, restore warns, and you should trust the archive's maker.

Two safety gates run before the restore proceeds:
  1. Schema-presence gate (B-8): if the target already carries a
     vornik-owned schema (migrations rows OR canonical PG types like
     artifact_class), the restore is refused. Override with --clean
     (drops vornik's objects, keeping the schema and its extensions,
     in the restore's own transaction: a failed restore changes
     nothing) or --allow-non-empty (proceeds anyway, usually fails on
     CREATE TYPE collisions).
  2. Row-count gate: refuses targets with non-empty projects/tasks
     tables. Override with --allow-non-empty.

Examples:
  # Fresh target — no vornik schema yet
  vornikctl restore --from vornik-backup-20260501-040000.tgz --force

  # Daemon already migrated the target; wipe + restore
  vornikctl restore --from <archive> --force --clean

  # Explicitly accept collisions (rarely useful)
  vornikctl restore --from <archive> --force --allow-non-empty

See https://docs.vornik.io "Backup and Restore" for the full matrix.


```
vornikctl restore [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--allow-non-empty` | `false` | permit restore into a DB with existing project/task rows |
| `--clean` | `false` | drop vornik's objects (not the schema or its extensions) in the restore's own transaction — a failed restore changes nothing |
| `--force` | `false` | required — confirms the daemon is stopped and the DB can be overwritten |
| `--from` |  | archive path (required) |

## vornikctl retention

Preview or apply retention pruning

Prune historical operational state older than the configured retention
windows. Defaults to preview mode — counts what would be pruned without
deleting anything. Add --apply to actually delete.

Windows default to:
  task_llm_usage  = 90 days
  tool_audit_log  = 180 days
  terminal tasks  = 60 days
  terminal execs  = 60 days
  artifacts       = 60 days  (DB + file on disk)

Minimum floor is 1 day regardless of config, and 180 days for
tool_audit_log (retention.tool_audit_floor_days).

Memory (project_memory_chunks) has no window by default. A memory class with a
period of its own expires by that period; memory_chunks_days, when set, also
deletes what is older.

Examples:
  vornikctl retention                          # preview all projects
  vornikctl retention --project family          # preview one project
  vornikctl retention --project family --apply  # actually prune family


```
vornikctl retention [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--apply` | `false` | actually delete rows (default: preview only) |
| `--json` | `false` | emit machine-readable JSON instead of a table |
| `--project` |  | operate on a single project (default: all) |

## vornikctl retention upgrade-dumps

Preview or prune the database dumps left by vornik-update.sh

Each run of vornik-update.sh writes a full database dump into
<dir>/vornik-upgrade-backup-<UTC>/. A dump is a complete copy of the
database, so an erasure made after it is undone in it. This command keeps
at most retention.upgrade_dump_keep dumps (default 2, newest first) and
removes a dump retention.upgrade_dump_grace_days (default 14) after the
upgrade that wrote it succeeded — or, for a run that did not succeed,
after a newer upgrade ran. The newest dump of a failed upgrade is kept.

Only the .dump file is removed; the binaries, config.yaml and STATE.txt
stay, and the removal is recorded in STATE.txt. Preview by default; add
--apply to delete. The daemon's retention sweeper applies the same rules
when retention.enabled is on.

Examples:
  vornikctl retention upgrade-dumps                 # preview, in your home directory
  vornikctl retention upgrade-dumps --apply
  vornikctl retention upgrade-dumps --dir /srv/vornik-backups --json


```
vornikctl retention upgrade-dumps [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--apply` | `false` | actually delete the dumps past the policy (default: preview only) |
| `--dir` |  | directory holding the vornik-upgrade-backup-* directories (default: retention.upgrade_dump_dir, else your home) |
| `--json` | `false` | emit machine-readable JSON |

## vornikctl skill

Export, import, and validate portable SWARM-SKILL.md files

Portable SKILL.md interop layer.

A SWARM-SKILL.md is a single Markdown file that bundles a workflow
plus the roles its steps reference, with YAML frontmatter shaped
after the agentskills.io SKILL.md spec. The file is publishable
(one file, one curl) and ingestable (one vornikctl call materialises
the workflow + roles into the deployed config tree).

## vornikctl skill export

Export a workflow + its roles as a portable SWARM-SKILL.md

Export packages the named workflow and the roles its steps reference
into a single SWARM-SKILL.md file with agentskills.io-shaped frontmatter.

Argument is always <project>/<workflow>:
  - <project> resolves to that project's swarm (where the roles live);
  - <workflow> selects which workflow in the registry to bundle.

The standard flag drops the metadata.vornik.* block so the resulting
file is consumable by non-vornik SKILL.md tools. Standard files are
one-way: they cannot be re-imported.

```
vornikctl skill export <project>/<workflow> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | Set the canonical author field |
| `--license` |  | Set the canonical license field (SPDX identifier) |
| `--standard` | `false` | Drop metadata.vornik.* — produce a clean agentskills.io SKILL.md |
| `--version` |  | Override the canonical version field |
| `-o`, `--output` |  | Write to file instead of stdout |

## vornikctl skill import

Materialise a SWARM-SKILL.md into the deployed configs tree

Import a SWARM-SKILL.md, writing a fresh WORKFLOW.md plus the
merged target swarm.

A target swarm is required — either the project's swarm (via
--project), an explicit swarm (--into-swarm), or a brand-new
swarm to create (--as-swarm).

Conflict detection is up-front: workflow IDs that already exist or
role names that collide are surfaced together before any write.

Use --dry-run to preview the writes without touching disk.

```
vornikctl skill import <file> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--as-swarm` |  | Create a new swarm with the imported roles (overrides --into-swarm) |
| `--configs-dir` |  | Configs directory (default: VORNIK_CONFIGS_DIR or ~/.config/vornik/configs) |
| `--dry-run` | `false` | Print the would-be writes without touching disk |
| `--into-swarm` |  | Merge the imported roles into this existing swarm (overrides --project) |
| `--project` |  | Resolve target swarm from this project's config |
| `--rename-role` | `[]` | Rewrite imported role names; repeat for multiple, format old=new |
| `--rename-workflow` |  | Change the imported workflow's ID |

## vornikctl skill info

Show detail about an installed skill

```
vornikctl skill info <handle>/<skill> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output as JSON |

## vornikctl skill install

Install a SWARM-SKILL.md from a local path, HTTPS URL, git URL, or registry handle

Resolve a source to a SWARM-SKILL.md, materialise its workflow + roles
into the deployed configs tree under a namespaced ID prefix, and record
the install in the ledger.

Source forms:
  ./skill.md                       local file
  file:///abs/path/skill.md        local file (URL form)
  https://example.com/skill.md     direct HTTPS GET
  git+https://github.com/h/r.git   git clone, picks SKILL.md at root
  vadim/research                   resolved via the registry index

--handle / --skill let an operator override the (handle, skill) tuple
the ledger records when installing from a non-registry source where
the canonical identity isn't otherwise known.

```
vornikctl skill install <source> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--allow-source-change` | `false` | Proceed even if the resolved source commit/content differs from what was pinned (supply-chain drift) |
| `--dry-run` | `false` | Resolve + validate without writing anything |
| `--force` | `false` | Re-install (overwrite materialised files) even when the ledger already has this skill |
| `--handle` |  | Override ledger handle when installing from a non-registry source |
| `--registry` |  | Override registry index URL (defaults to VORNIK_SKILL_REGISTRY_URL or https://skills.vornik.io) |
| `--skill` |  | Override ledger skill name when installing from a non-registry source |

## vornikctl skill list

List installed skills

```
vornikctl skill list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output as JSON |

## vornikctl skill rate

Submit a rating for an installed skill

POST {handle, skill, stars} to <registry>/rating.

Best-effort: a 404 / network failure is reported but doesn't
return a non-zero exit (so a busted registry doesn't break
scripts).

```
vornikctl skill rate <handle>/<skill> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--registry` |  | Override registry URL |
| `--stars` | `0` | Stars (1-5) |

## vornikctl skill register

Print PR-submit instructions for the registry index

Build a skills.yaml row for <handle>/<skill> and print
either:

  - The exact YAML snippet to append to the registry repo's
    skills.yaml (default), so the operator can submit a PR
    manually; OR
  - With --gh, run "gh pr create" against the registry's
    SkillRegistryRepo (default skills.vornik.io). Requires
    the gh CLI on PATH.

```
vornikctl skill register <handle>/<skill> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--description` |  | One-line description |
| `--gh` | `false` | Open a PR via gh CLI instead of printing the snippet |
| `--git-url` |  | Git URL the new skill installs from (required) |
| `--homepage` |  | Project homepage URL |
| `--registry` |  | Override registry index URL |
| `--tag` | `[]` | Tag (repeat for multiple) |

## vornikctl skill remove

Remove an installed skill (deletes materialised files + ledger row)

Delete the workflow and swarm files that an install wrote, and the ledger row.

Nothing is deleted while a project or another workflow uses one of the files.
A file that was edited since the install, or was installed by a version that did
not record its content, is deleted only with --force.

```
vornikctl skill remove <handle>/<skill> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--force` | `false` | Also delete files that were edited since the install, or whose installed content is not recorded |
| `--keep-mirror` | `false` | Keep the source mirror copy (default: delete) |

## vornikctl skill search

Search the registry index

Fetch <registry>/index.json and filter by query.

Query matches case-insensitively against handle, skill name,
description, and tag list. Empty query lists every skill in the
index. The registry URL defaults to https://skills.vornik.io;
override with --registry or VORNIK_SKILL_REGISTRY_URL.

```
vornikctl skill search [<query>] [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output as JSON |
| `--registry` |  | Override registry index URL |

## vornikctl skill update

Re-fetch the source for an installed skill and re-materialise

```
vornikctl skill update [<handle>/<skill>] [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--all` | `false` | Update every installed skill |

## vornikctl skill validate

Validate a SWARM-SKILL.md file or directory of files

Validate a SWARM-SKILL.md file or every *.md immediate child of a directory.

Enforces the agentskills.io / SKILL.md frontmatter shape plus the
vornik payload consistency rules:
  - name (required, lowercase-hyphens, ≤64 chars)
  - description (required, ≤1024 chars)
  - version (required, semver shape)
  - author / license (recommended; warnings only)
  - metadata.vornik.schema_version must be 1 (when present)
  - every workflow step has a prompt
  - every step's role exists in metadata.vornik.roles
  - file size ≤100k chars; warns over 15k

Exit code 0 on clean or warnings-only; 1 on any ERROR finding.

```
vornikctl skill validate <path> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--fix` | `false` | Print suggested replacements for findings that have a mechanical hint |
| `--json` | `false` | Output the validation report as JSON |

## vornikctl swarm

Inspect swarm definitions

## vornikctl swarm list

List swarms

```
vornikctl swarm list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |

## vornikctl swarm show

Show one swarm's full definition (roles, prompts, permissions)

```
vornikctl swarm show <swarmId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |

## vornikctl tail

Tail task logs (alias for `vornikctl task tail`)

Alias for `vornikctl task tail`. Prints current container logs for a running task, or the latest persisted failure/result excerpt after completion.

```
vornikctl tail <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-f`, `--follow` | `false` | Poll and print appended log lines |
| `-n`, `--lines` | `200` | Number of lines to show |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task

Manage tasks

Inspect, list, cancel, and retry tasks in the vornik control plane.

## vornikctl task amend

Amend the task brief; re-queues from non-running state

```
vornikctl task amend <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | Display label, stored as client-supplied; the author of record is the authenticated key or session |
| `--new-brief` |  | New brief text |
| `--reason` |  | Optional reason for the amendment |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task answer

Reply to an open checkpoint and re-queue the task

```
vornikctl task answer <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | Display label, stored as client-supplied; the author of record is the authenticated key or session |
| `--budget-usd` | `0` | The task's new budget in dollars, with --choice increase on a budget question (administrators) |
| `--checkpoint` |  | Checkpoint message id (required) |
| `--choice` |  | Selected option id (for decision checkpoints) |
| `--content` |  | Message content |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task cancel

Cancel a task

Cancel a task by ID. Tasks in PENDING, QUEUED, LEASED, RUNNING,
WAITING_FOR_CHILDREN, AWAITING_INPUT, AWAITING_EXTERNAL or PAUSED status can be
cancelled.

Cancelling a parent also cancels every unfinished descendant (children, their
children, and so on): PENDING, QUEUED, LEASED, RUNNING, WAITING_FOR_CHILDREN,
PAUSED, AWAITING_INPUT, AWAITING_EXTERNAL and AWAITING_APPROVAL ones alike, and
stops their running containers. Each records that it was cancelled with its
ancestor. Finished descendants are left as they are.

```
vornikctl task cancel <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task close

Close a task (operator-confirmed terminal)

```
vornikctl task close <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | Display label, stored as client-supplied; the author of record is the authenticated key or session |
| `--reason` |  | Optional closure reason |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task directive

Post a directive (course correction) — re-queues the task on non-running state

```
vornikctl task directive <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | Display label, stored as client-supplied; the author of record is the authenticated key or session |
| `--content` |  | Message content |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task explain

Generate a post-mortem explanation for a terminal task

Joins the task's failure context (last error, step outcomes, recent
tool calls, container log tail) and asks the configured chat
provider for an operator-friendly paragraph explaining what went
wrong and what to try next.

By default prints just the summary paragraph. Pass --show-data to
also dump the structured inputs the model saw, or --json for the
full machine-readable response.

```
vornikctl task explain <task-id> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |
| `--show-data` | `false` | Print the structured inputs the model saw alongside the summary |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task get

Get a single task's details

Fetch one task by ID. Prints the task envelope (status, type, priority, creation time, who started it) and, with --json, the full API response including payload.

```
vornikctl task get <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task list

List tasks

List tasks for a project, newest first, optionally filtered by status.

Shows 20 tasks unless --limit or --all says otherwise. When more tasks match
than are shown, the last line says so: "Showing 20 of 72 tasks; pass --all
(or --limit N) to see the rest." --active lists every unfinished task
(PENDING, QUEUED, LEASED, RUNNING, WAITING_FOR_CHILDREN, AWAITING_INPUT,
AWAITING_EXTERNAL, PAUSED, AWAITING_APPROVAL), including parents waiting on
their children. The PARENT column names the task a child was delegated from.

Examples:
  vornikctl task list -p my-project --active --all
  vornikctl task list -p my-project --status QUEUED,WAITING_FOR_CHILDREN
  vornikctl task list -p my-project --limit 100 --json

```
vornikctl task list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--active` | `false` | Every unfinished status, including parents in WAITING_FOR_CHILDREN (not with --status) |
| `--all` | `false` | Show every matching task (pages through the API) |
| `--json` | `false` | Output in JSON format |
| `--limit` | `20` | Show at most N tasks |
| `--offset` | `0` | Skip the first N matching tasks (the nextOffset of a --json run continues it) |
| `-p`, `--project` |  | Project ID (required) |
| `-s`, `--status` |  | Filter by status; a comma-separated list matches any (PENDING, QUEUED, LEASED, RUNNING, WAITING_FOR_CHILDREN, AWAITING_APPROVAL, AWAITING_INPUT, AWAITING_EXTERNAL, PAUSED, COMPLETED, FAILED, CANCELLED, CLOSED) |

## vornikctl task message

Post a message to a task's conversation thread

```
vornikctl task message <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--author` |  | Display label, stored as client-supplied; the author of record is the authenticated key or session |
| `--content` |  | Message content |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task messages

List a task's conversation messages

```
vornikctl task messages <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task pause

Pause an active task

```
vornikctl task pause <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task resume

Resume a paused task

End a task's pause.

A run that was paused goes on at the step it stopped in; finished steps do not
run again. A task that waited for an approval, an answer or its subtasks goes
back to waiting: resuming it approves nothing. A task without a paused run (it
never started, or its last run failed) starts at its first step.

The answer names what the task became. It is refused while the pause is still
stopping the run; try again in a moment.

```
vornikctl task resume <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task retry

Retry a task

Retry a failed or cancelled task by ID. The task is re-queued for execution.

```
vornikctl task retry <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--reset-attempts` | `false` | Reset attempt counter to 1 |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task submit

Submit a new task

Submit a new task to a project's queue. The --prompt flag is the
operator-friendly shortcut for the context.prompt payload shape every
researcher role already reads; for custom shapes use --context-json.

Examples:
  vornikctl task submit -p family --prompt "Summarise yesterday's scans"
  vornikctl task submit -p snake --task-type feature --prompt "Implement X"
  vornikctl task submit -p n8n-agents --workflow adaptive --prompt "..." --priority 10

```
vornikctl task submit [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--attach` | `[]` | Attach a file as an input artifact (snapshotted + auto-extracted into project memory). Repeatable; e.g. --attach book.epub --attach paper.pdf |
| `--context-json` |  | Raw JSON object to set as the task context (mutually exclusive with --prompt) |
| `--idempotency-key` |  | Optional idempotency key; duplicate submits return the existing task |
| `--json` | `false` | Output the raw API response instead of the human summary |
| `--priority` | `0` | Priority 0-100; 0 uses the project's default |
| `--prompt` |  | Task prompt — shorthand for --context-json '{"prompt":"..."}' |
| `--task-type` | `research` | Task type label (free-form; surfaces in `task list`) |
| `--workflow` |  | Override the project's default workflow |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl task tail

Tail task logs

Print current container logs for a running task, or the latest persisted failure/result excerpt after completion.

```
vornikctl task tail <taskId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `-f`, `--follow` | `false` | Poll and print appended log lines |
| `-n`, `--lines` | `200` | Number of lines to show |
| `-p`, `--project` |  | Project ID (required) |

## vornikctl version

Print the version number

```
vornikctl version
```

## vornikctl workflow

Inspect workflow definitions

## vornikctl workflow list

List workflows

```
vornikctl workflow list [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |

## vornikctl workflow show

Show one workflow's full definition

```
vornikctl workflow show <workflowId> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--json` | `false` | Output in JSON format |

## vornikctl workflow validate

Validate a WORKFLOW.md file or a directory of workflows against the SKILL.md shape

Validate a WORKFLOW.md file or every *.md immediate child of a directory.

Enforces the agentskills.io / SKILL.md frontmatter shape:
  - name (required, lowercase-hyphens, ≤64 chars)
  - description (required, ≤1024 chars)
  - version (required, semver shape)
  - author / license (recommended; warnings only)
  - metadata.related_skills (optional list of name-shaped entries)
  - file size ≤100k chars; warns over 15k
  - body must have a '## Prompts' section when frontmatter
    declares agent steps with no inline 'prompt:'

Exit code 0 on clean or warnings-only; 1 on any ERROR finding.

The --fix flag prints suggested replacements inline; writing
them back is out of scope and remains a manual edit.

```
vornikctl workflow validate <path> [flags]
```

| Flag | Default | Description |
|---|---|---|
| `--fix` | `false` | Print suggested fixes for findings that have a mechanical hint |
| `--json` | `false` | Output the validation report as JSON |

