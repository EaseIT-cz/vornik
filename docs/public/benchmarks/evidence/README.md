---
disclosure: never
---

# Run evidence for the published rows

One `*.manifest.json` per run behind a row in [results.md](../results.md). A published
row that cannot be audited is an assertion, so the provenance of every run is committed
here rather than left on one host.

Each manifest is the harness's own output, copied unmodified. It carries:

- `comparability_key` and the full `comparability_fields` it was computed from — this
  is what makes a row's axis checkable rather than described. The key is a sha256 over
  every field in the order listed, each contributed as its NUL-terminated name followed
  by its NUL-terminated value, so it can be recomputed from the manifest alone and must
  match the value recorded beside it.
- `trust` — the harness's own verdict. A run stamped `trustworthy: false` is not
  published; those verdicts are why several runs from the same week are absent.
- `dataset_sha256` — pins the dataset revision.
- `finished_at` — the only thing tying a run to a release, because the manifest
  records no daemon or harness revision. Release attribution for these rows was
  therefore reconstructed by matching this timestamp against the commit history, which
  is why one row names a commit rather than a tag.

## What is deliberately NOT here

`results.json` and `journal.jsonl` from the same runs stay out of version control.
They embed LongMemEval question text and gold document ids, and this project does not
vendor the dataset — it belongs to its authors, and `index.md` tells you to fetch it
from Hugging Face. Committing the scored output would vendor it by the back door, into
the public CE export as well.

The manifests carry no dataset content: hashes, model names, retrieval parameters and
verdicts only.

## Which run backs which row

| Row in `results.md` | Manifests | Key |
|---|---|---|
| `2026.8.7-48-g0e450f9c` (shipped as 2026.8.8), warm 6-item axis | `reproduce-{1,2,3}` | `e865104e9959` |
| `2026.8.8-40-g2698eb67`, cold 120-item axis | `postfix-20260821-{qwen38-27b,r2,r3}` | `93a6e7a0729b` |
| `2026.8.9-50-g4b343821`, cold 120-item axis | `head-20260827-6ab-r{1,2,3}` | `93a6e7a0729b` |
| `2026.8.9-50-g4b343821`, cold 6-item axis | `head-20260827-tr6-r{1,2,3}` | `e865104e9959` |

Note that the 6-item cold manifests share key `e865104e9959` with the WARM
`reproduce-*` manifests: the key does not encode corpus warmth. Check the run date
against 2026-08-21 to tell the two regimes apart until that is fixed.

The `2026.8.3-13-g13476b8f` baseline row predates this directory; its run artifacts
were not retained, which is the omission this directory exists to stop repeating.

## Agent-quality rollups

One `agent-*.rollup.json` per arm behind an agent-quality row, the output of
`vornikctl bench agent rollup --json` over that arm's journals, unmodified
except for indentation:

- `learning-2x2-gemma4-{A,B,C}.rollup.json`: the 2026-11 learning study's arms
  (`gemma-4-26b-a4b`; A and B on `2026.11.7-13-gb1920cb86`, C on `d03f91fec`),
  123 measured runs each, each rolled up with its own arm's harness.
  `learning-2x2-gemma4-paired.json` holds every task's mean tokens per arm and
  the pre-registered paired tests, so the result can be recomputed from it.
- `small-model-qwen4-{A,B3,D}.summary.json`: the 2026-12 small-model study's
  arms (`Qwen4-35B-A3B`; A on `2026.12.1-143-ge224ccfac`, B3 on
  `2026.12.2-96-g52f7eaf92`, D on `2026.12.2-157-ge9112b7f3`), 274 measured
  runs each. These are summaries computed from each arm's journals, not the
  harness's rollup: D's attempts run as child tasks the journals do not
  record, so its rollup's tokens, cost, time and tool calls are near zero
  and wrong. D's tokens per run are read from the bench database instead,
  and each file says how its tokens were counted.
  `small-model-qwen4-paired.json` holds every task's mean pass and
  completion per arm (task ids only, no task text) and the pre-registered
  sign tests, so the result can be recomputed from it.
- `agent-20261031-off.rollup.json` and `agent-20261031-on.rollup.json`: the
  2026-10-31 row (`gemma-4-26b-a4b`, `2026.10.7-94-g3246baad0`), without and
  with container hardening; 90 journals each.

A rollup carries the arm's name, attempts, cost, failures by class, and the
efficiency and accuracy figures the row quotes. It carries no host detail:
each was scanned for addresses, paths and names before it was committed. The
2026.9.0 row has no rollup here; its journals are not on hand.

## Community submission results

`submissions/<id>/` holds the result files for a community submission whose
run lives in the public repository under `benchmarks/submissions/<id>/`:
`verification.json` (the checks' verdict, who ran them, and a hash of the
submission), `reproduction.json` (the sample drawn for reproduction) and
`reproductions/` (each comparison). They are kept here, not beside the
submission, so a result can only come from a maintainer. The results page's
community table is generated from them at each docs build.
