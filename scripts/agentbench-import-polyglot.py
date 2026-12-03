#!/usr/bin/env python3
"""Import Aider Polyglot's Go and Python exercises as an agent-benchmark task set.

Benchmark design, Amendment 2026-11-16 (GitHub #650 phase 1). The polyglot
repository has no licence, so it is used only to SELECT exercises; their
content is read from the Exercism tracks (MIT, "Copyright (c) 2021 Exercism"),
whose LICENSE is copied beside the set as its NOTICE.

    agentbench-import-polyglot.py --polyglot DIR --go DIR --python DIR --out DIR
    agentbench-import-polyglot.py --set v3 --go DIR --python DIR --v2 V2.json \
        [--admission-failures FILE] --seed N --out DIR

v3 (benchmark design §12.45.1, GitHub #955) takes every active practice
exercise of each track's config.json instead of Aider's list, carries v2's
tasks verbatim (their files are not rewritten), records admission failures
and the counts in testdata/polyglot/SOURCE-v3.json, and splits a seeded,
stratified warm-up by largest remainder; the rest is the calibration set.

Each DIR is a git clone; the commits are recorded in polyglot/SOURCE.json.
Running it twice on the same commits writes the same files, so the task-set
digest is stable. Per exercise it writes, under OUT/testdata/polyglot/<lang>/<slug>/ (testdata, so
the go tool never builds the vendored files as packages of this module):
  seed/        the stub files the agents start from (and go.mod for Go)
  suite/       the exercise's own tests: the hidden acceptance suite. Go files
               become zz_acceptance_<name> with func Test<X> renamed
               TestAcceptance_<X>, since the grader runs ^TestAcceptance_.
  reference/   Exercism's example solution under the stub's name, for the
               reference-must-pass guard
and OUT/polyglot-go-python-v1.json, one exploratory dev-pipeline task each.
"""

import argparse
import json
import math
import random
from fractions import Fraction
import re
import shutil
import subprocess
import sys
from pathlib import Path

LANGS = {"go": "Go", "python": "Python"}

# Exercises the hidden-suite grader cannot judge, left out with the reason.
# Found by the reference-must-pass, stub-must-fail guard
# (TestPolyglotSuites_PassTheReferenceAndFailTheStub_650).
EXCLUDED = {
    "go/markdown": "a refactoring exercise: the stub already passes its suite, so the suite cannot tell a solution from the start",
    "go/ledger": "a refactoring exercise: the stub already passes its suite, so the suite cannot tell a solution from the start",
    "go/counter": "the solution is a test suite that must catch buggy implementations; the hidden-suite grader cannot judge it",
    "go/robot-simulator": "its later steps are behind step2/step3 build tags the grader does not set, so most of the suite would never run",
}
SET_NAME = "polyglot-go-python-v1.json"
# Under testdata/, which the go tool ignores: the vendored suites and
# references are not packages of this module.
DATA = "testdata/polyglot"
TEST_FUNC = re.compile(r"^func Test(\w+)\(", re.MULTILINE)
GO_DIRECTIVE = re.compile(r"^go \S+$", re.MULTILINE)


def commit(repo: Path) -> str:
    return subprocess.run(["git", "-C", str(repo), "rev-parse", "HEAD"], check=True,
                          capture_output=True, text=True).stdout.strip()


def read(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def write(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def prompt(lang: str, slug: str, ex: Path) -> str:
    docs = ex / ".docs"
    text = read(docs / "instructions.md").strip()
    extra = docs / "instructions.append.md"
    if extra.exists():
        text += "\n\n" + read(extra).strip()
    target = f"polyglot/{lang}/{slug}"
    return (f"Solve the {LANGS[lang]} exercise in {target}. Its files are already there: implement them so "
            f"the exercise is complete, keeping every existing function name and signature, and do not rename "
            f"the files or move them. You may write your own tests; the exercise is graded by tests you will "
            f"not see.\n\n## Instructions\n\n{text}\n")


BUILD_TOKEN = re.compile(r"\s*(\(|\)|!|&&|\|\||[A-Za-z0-9_.]+)")


def compiled_untagged(src: str, go_version: str) -> bool:
    """Whether the go tool compiles this file with no -tags set, as go/build
    reads it: the //go:build line in the comment block before the package
    clause, evaluated with only the toolchain's own tags true (review 5125 F1)."""
    expr = None
    for line in src.splitlines():
        line = line.strip()
        if line.startswith("package "):
            break
        if line.startswith("//go:build"):
            expr = line[len("//go:build"):].strip()
        elif line and not line.startswith("//"):
            break
    if expr is None:
        return True
    minor = int(go_version.split(".")[1])

    def known(tag: str) -> bool:
        m = re.fullmatch(r"go1\.(\d+)", tag)
        return tag in ("linux", "unix", "gc", "amd64", "arm64") or bool(m and int(m.group(1)) <= minor)

    toks, pos = [], 0
    while pos < len(expr):
        m = BUILD_TOKEN.match(expr, pos)
        if not m:
            raise SystemExit(f"cannot read build constraint {expr!r}")
        toks.append(m.group(1))
        pos = m.end()

    def parse_or(i):
        v, i = parse_and(i)
        while i < len(toks) and toks[i] == "||":
            w, i = parse_and(i + 1)
            v = v or w
        return v, i

    def parse_and(i):
        v, i = parse_not(i)
        while i < len(toks) and toks[i] == "&&":
            w, i = parse_not(i + 1)
            v = v and w
        return v, i

    def parse_not(i):
        if toks[i] == "!":
            v, i = parse_not(i + 1)
            return not v, i
        if toks[i] == "(":
            v, i = parse_or(i + 1)
            return v, i + 1
        return known(toks[i]), i + 1

    return parse_or(0)[0]


def import_exercise(lang: str, slug: str, ex: Path, out: Path, go_version: str) -> dict:
    cfg = json.loads(read(ex / ".meta" / "config.json"))["files"]
    dest = out / DATA / lang / slug
    shutil.rmtree(dest, ignore_errors=True)
    tests = set(cfg["test"])
    if lang == "go":
        # Every *_test.go is the suite's, listed or not: resistor-color-tolerance
        # and save-the-cow keep their tables in a cases_test.go config.json does
        # not list, so the suite did not build (§12.45.1 admission, #955). No v1
        # exercise has an unlisted test file, so v1 imports the same files.
        tests |= {p.name for p in ex.glob("*_test.go")}
        # A test file whose build constraint is false with no tags set
        # (series' first and asktoomuch extras) is never compiled: the
        # grader sets no tags. It is not part of the suite.
        tests = {t for t in tests if compiled_untagged(read(ex / t), go_version)}
    # Editor files are read-only support code the solution builds on (types,
    # interfaces). They are in the seed, so the agents see them, and in the
    # suite, so grading restores them whatever the pipeline did to them.
    editor = list(cfg.get("editor", []))
    seed_files = list(cfg["solution"]) + editor
    if lang == "go":
        seed_files.append("go.mod")
    for rel in sorted(seed_files):
        body = read(ex / rel)
        if rel == "go.mod":
            # The track tracks the newest Go; the grader runs the agent
            # image's toolchain, so the module asks for that version.
            body = GO_DIRECTIVE.sub("go " + go_version, body)
        write(dest / "seed" / rel, body)
    for rel in sorted(tests):
        body = read(ex / rel)
        name = Path(rel).name
        if lang == "go":
            body = TEST_FUNC.sub(r"func TestAcceptance_\1(", body)
            name = "zz_acceptance_" + name
        write(dest / "suite" / name, body)
    for rel in sorted(editor):
        write(dest / "suite" / Path(rel).name, read(ex / rel))
    solutions = cfg["solution"]
    examples = cfg["example"]
    if len(examples) != len(solutions):
        raise SystemExit(f"{lang}/{slug}: {len(examples)} example file(s) for {len(solutions)} solution file(s)")
    # Paired by position, as the config lists them (review-20261116-a5b7 L1).
    for sol, example in zip(solutions, examples):
        write(dest / "reference" / sol, read(ex / example))
    if lang == "go":
        # Upstream files are not always gofmt-clean (react's suite is not),
        # and this repository lints every tracked Go file.
        go_files = sorted(str(p) for p in dest.rglob("*.go"))
        subprocess.run(["gofmt", "-w", *go_files], check=True)
    target = f"polyglot/{lang}/{slug}"
    return {
        "id": f"pg-{lang}-{slug}",
        "name": f"polyglot/{lang}: {slug}",
        "tier": "exploratory",
        "workflow": "dev-pipeline",
        "targets": [target],
        "seed": f"{DATA}/{lang}/{slug}/seed",
        "acceptance": f"{DATA}/{lang}/{slug}/suite",
        "prompt": prompt(lang, slug, ex),
    }


NOTICE_HEAD = (
    "The exercises under this directory are from Exercism (https://exercism.org), used under the MIT\n"
    "licence below. The v1 and v2 sets follow Aider's polyglot benchmark selection; v3 takes every active exercise\n"
    "of the two tracks. The Go and Python tracks carry the same licence text.\n\n"
)


def bucket(difficulty: int) -> str:
    """Exercism's per-track difficulty in §12.45's three buckets."""
    return "1-3" if difficulty <= 3 else "4-7" if difficulty <= 7 else "8-10"


def warmup_split(strata: dict, size: int, seed: int) -> dict:
    """Largest-remainder quotas summing to size (ties by stratum name), each
    stratum's quota taken from a shuffle seeded with the seed and the stratum.
    Returns {stratum: {"n", "quota", "warmup"}} (design §12.45.1 rule 3)."""
    total = sum(len(ids) for ids in strata.values())
    exact = {k: Fraction(len(ids) * size, total) for k, ids in strata.items()}
    quota = {k: math.floor(v) for k, v in exact.items()}
    for k in sorted(exact, key=lambda k: (-(exact[k] - quota[k]), k))[:size - sum(quota.values())]:
        quota[k] += 1
    out = {}
    for k in sorted(strata):
        ids = sorted(strata[k])
        random.Random(f"{seed}:{k}").shuffle(ids)
        out[k] = {"n": len(ids), "quota": quota[k], "warmup": sorted(ids[:quota[k]])}
    return out


def import_v3(a) -> int:
    v2 = {t["id"]: t for t in json.loads(read(a.v2))}
    failures = json.loads(read(a.admission_failures)) if a.admission_failures else {}
    tracks = {"go": a.go, "python": a.python}
    counts = {"examined": 0, "deprecated": 0, "excluded_by_hand": 0, "excluded_by_admission": 0, "admitted": 0}
    tasks, strata = [], {}
    for lang in sorted(LANGS):
        for e in json.loads(read(tracks[lang] / "config.json"))["exercises"]["practice"]:
            slug, tid = e["slug"], f"pg-{lang}-{e['slug']}"
            counts["examined"] += 1
            if e.get("status") == "deprecated":
                # Counted here even when also excluded by hand (go/counter is).
                counts["deprecated"] += 1
                continue
            if f"{lang}/{slug}" in EXCLUDED:
                counts["excluded_by_hand"] += 1
                continue
            if tid in failures:
                counts["excluded_by_admission"] += 1
                shutil.rmtree(a.out / DATA / lang / slug, ignore_errors=True)
                continue
            if tid in v2:
                # Verbatim: id, prompt, seed (#956's corrections) and suite. Its
                # files are not re-imported, so the Go suite rule below does not
                # reach them; no v2 Go exercise has an unlisted or tagged test
                # file (checked 2026-11-29), and admission runs on v3 as a whole.
                task = v2[tid]
            else:
                ex = tracks[lang] / "exercises" / "practice" / slug
                if not ex.is_dir():
                    raise SystemExit(f"{lang}/{slug} is in the track's config.json but has no exercise directory")
                task = import_exercise(lang, slug, ex, a.out, a.go_version)
            counts["admitted"] += 1
            tasks.append(task)
            strata.setdefault(f"{lang}/{bucket(e['difficulty'])}", []).append(tid)
    # A hand exclusion that names no exercise of its track is recorded, so
    # the denominator says which exclusions applied (review 5125 F3).
    unmatched = sorted(k for k in EXCLUDED if k.split("/", 1)[1] not in
                       {e["slug"] for e in json.loads(read(tracks[k.split("/", 1)[0]] / "config.json"))["exercises"]["practice"]})
    split = warmup_split(strata, a.warmup, a.seed)
    warm = {i for s in split.values() for i in s["warmup"]}
    tasks.sort(key=lambda t: t["id"])
    base = "polyglot-go-python-v3"
    write(a.out / f"{base}.json", json.dumps(tasks, indent=1, ensure_ascii=False) + "\n")
    write(a.out / f"{base}-warmup.json", json.dumps([t for t in tasks if t["id"] in warm], indent=1, ensure_ascii=False) + "\n")
    write(a.out / f"{base}-calibrate.json", json.dumps([t for t in tasks if t["id"] not in warm], indent=1, ensure_ascii=False) + "\n")
    write(a.out / DATA / "NOTICE", NOTICE_HEAD + read(a.go / "LICENSE"))
    source = {
        "go": {"repository": "github.com/exercism/go", "commit": commit(a.go)},
        "python": {"repository": "github.com/exercism/python", "commit": commit(a.python)},
        "go_directive": a.go_version,
        "excluded": EXCLUDED,
        "excluded_by_admission": dict(sorted(failures.items())),
        "excluded_unmatched": unmatched,
        "counts": counts,
        "split": {"seed": a.seed, "warmup": a.warmup, "strata": split},
    }
    write(a.out / DATA / "SOURCE-v3.json", json.dumps(source, indent=1) + "\n")
    print(f"wrote {len(tasks)} tasks ({len(warm)} warm-up) to {a.out / (base + '.json')}")
    return 0


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--set", choices=["v1", "v3"], default="v1")
    ap.add_argument("--polyglot", type=Path, help="Aider's polyglot clone (v1 only)")
    ap.add_argument("--v2", type=Path, help="the v2 task set, carried verbatim (v3 only)")
    ap.add_argument("--admission-failures", type=Path,
                    help="JSON {task id: reason} from the admission tests, excluded and recorded (v3 only)")
    ap.add_argument("--seed", type=int, default=0, help="the warm-up split's seed (v3 only)")
    ap.add_argument("--warmup", type=int, default=40, help="the warm-up set's size (v3 only)")
    ap.add_argument("--go", required=True, type=Path)
    ap.add_argument("--python", required=True, type=Path)
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--go-version", default="1.26",
                    help="the go directive written into each exercise's go.mod: the agent image's Go")
    a = ap.parse_args()
    if a.set == "v3":
        if a.v2 is None:
            ap.error("--set v3 needs --v2")
        return import_v3(a)
    if a.polyglot is None:
        ap.error("--polyglot is required for v1")
    tracks = {"go": a.go, "python": a.python}
    tasks = []
    for lang in sorted(LANGS):
        selected = sorted(p.name for p in (a.polyglot / lang / "exercises" / "practice").iterdir() if p.is_dir())
        for slug in selected:
            if f"{lang}/{slug}" in EXCLUDED:
                shutil.rmtree(a.out / DATA / lang / slug, ignore_errors=True)
                continue
            ex = tracks[lang] / "exercises" / "practice" / slug
            if not ex.is_dir():
                raise SystemExit(f"{lang}/{slug} is selected by the polyglot list but missing from the Exercism track")
            tasks.append(import_exercise(lang, slug, ex, a.out, a.go_version))
    write(a.out / SET_NAME, json.dumps(tasks, indent=1, ensure_ascii=False) + "\n")
    write(a.out / DATA / "NOTICE", NOTICE_HEAD + read(a.go / "LICENSE"))
    source = {
        "selection": {"repository": "github.com/Aider-AI/polyglot-benchmark", "commit": commit(a.polyglot)},
        "go": {"repository": "github.com/exercism/go", "commit": commit(a.go)},
        "python": {"repository": "github.com/exercism/python", "commit": commit(a.python)},
        "go_directive": a.go_version,
        "excluded": EXCLUDED,
        "tasks": len(tasks),
    }
    write(a.out / DATA / "SOURCE.json", json.dumps(source, indent=1) + "\n")
    print(f"wrote {len(tasks)} tasks to {a.out / SET_NAME}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
