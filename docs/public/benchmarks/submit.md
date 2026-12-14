# Submit a benchmark result

You can put your own agent benchmark run on the [results page](results.md).
Run a published task set with the shipped harness, open a pull request with
the run's journals and evidence, and the run is checked. A different person
can then reproduce part of it. This page covers what to send, what the
checks prove, and what they cannot prove.

## 1. Run the comparison

Follow [Run a model comparison](../guides/run-a-model-comparison.md). Use
a published task set: its cut date is the day it became public, and the
table shows whether your run began before it. The reproduce script writes
everything a submission needs, including each task's produced files under
`<out>/evidence/`.

Keep every run you start. You will declare how many you made.

## 2. Package it

Open a pull request against `EaseIT-cz/vornik` that adds one directory under
`benchmarks/submissions/`, named `<yyyy-mm-dd>-<model>-<scaffold>` in
lowercase letters, digits, dots and dashes:

| Path | What it holds |
|---|---|
| `journals/*.json` | the run's journals, unedited |
| `prereg.json` | the pre-registration, unedited since the run |
| `evidence/<task>-r<repeat>/` | the files each graded repeat produced, as the harness wrote them |
| `submission.json` | `model`, `endpoint_kind` (`open-weights` or `hosted`), `max_tokens`, `temperature`, `agent_image` (by digest, `…@sha256:<64 hex>`), `attempted_runs` (at least 1), optional `notes` |

The results of the checks are not part of your submission. A maintainer
runs the checks and keeps the result files in Vornik's own repository, so
nobody can add a result to a pull request; a file with a result's name in
your directory is just a file. Each result records a hash of your
directory, so a change after the check shows your row as unverified. The
limit is 200 MB and 100,000 files per submission.

Check it yourself before you open the pull request:

```bash
vornikctl bench agent verify-submission <dir> --tasks <task-set.json> --pull
```

## 3. What the checks prove

`verify-submission` runs six checks. Any one that fails refuses the
submission and gives the reason.

| Check | What it proves |
|---|---|
| 1. Versions and image | The harness version is current, the run was scored by a build from a published commit, and the agent image pulled by its digest is the image the journals recorded. |
| 2. Published set, unedited pre-registration | The task set is a published one, and the pre-registration is the one the run was made under. |
| 3. Scores | Every number on the table is computed from the journals. No summary is accepted. |
| 4. Re-grade | Every graded repeat is graded again with the same grader the run used. The result must equal the journal's, for passes and failures alike. |
| 5. Completeness | Every task appears exactly the pre-registered number of times. A dropped failure refuses the submission. |
| 6. Evidence | Every produced file is present and matches the hash in the journal. Symlinks and files from outside the run are refused. |

The verdicts are **checked** (exit 0), **refused** (exit 1), **not
verified** (exit 2: run without `--pull`, so the image was not confirmed)
and **unchecked** (exit 3: over the size limit or the time limit, which is
never counted as refused).

## 4. Reproduction

When a submission is checked, a maintainer draws a random sample of its
tasks: 20 % of the set and at least 20 tasks, or the whole set if it has
fewer than 20. The seed comes from a cryptographic source after
verification, so nobody can know the sample in advance. Anyone with a
different GitHub account can then run that sample with the same
configuration and open a pull request with their journals.

The comparison is made task by task on the sample. It takes the difference
in pass rate, with a 95 % paired t interval over the tasks:

- **reproduced**: the interval contains zero and is narrower than 30 points;
- **not reproduced**: the interval excludes zero;
- **inconclusive**: anything else.

A hosted model can change behind the same name. A hosted model's "not
reproduced" result more than 30 days after the original run is shown as
**inconclusive (the model may have changed)**. A reproduction from the
submitter's own account is shown but never counted. With 20 tasks and
differences in steps of a half, the t interval is an approximation.

## 5. What no check proves

- Which model wrote the files: a submitter could run a stronger model and
  name a weaker one. Reproduction tests that, statistically.
- That the journal was your only run. `attempted_runs` is a declaration.
- That two accounts belong to two people.
- When a hosted model's training data ends: the cut date shows when a task
  set became public, not whether a model saw it.

Until the checks run in CI, a maintainer runs them and commits the result
files to Vornik's own repository. The table's **Verified by** column names
who. A submission found to
be false is removed with a note, and the pull request keeps the record of
who sent it.
