#!/usr/bin/env python3
"""Choose the v3 measured set from the calibration journals (benchmark design
§12.45.1 rule 5, GitHub #955).

    agentbench-v3-measured-set.py --calibrate SET.json --journals DIR --repeats 3 --out MEASURE.json

A task leaves only when its runs carry no information on either endpoint:
every run finished and passed its hidden tests, or no run finished and none
passed. Every other task is measured, including one that finishes and fails
every time. A task without exactly --repeats runs is refused: the rule is
defined on complete calibration. Prints the denominator.
"""

import argparse
import json
import sys
from pathlib import Path


def runs_by_task(journals: Path) -> dict:
    runs = {}
    for f in sorted(journals.glob("*-taskbatch-*.json")):
        # The harness writes each batch's input beside its journal as
        # c<rep>-taskbatch-<n>-tasks.json, a list of task definitions; skip it.
        if f.name.endswith("-tasks.json"):
            continue
        for r in json.loads(f.read_text())["taskRuns"]:
            passed = (r.get("acceptance") or {}).get("outcome") == "passed"
            runs.setdefault(r["taskId"], []).append((bool(r["succeeded"]), passed))
    return runs


def informative(runs: list) -> bool:
    finished = {f for f, _ in runs}
    passed = {p for _, p in runs}
    if finished == {True} and passed == {True}:
        return False
    if finished == {False} and passed == {False}:
        return False
    return True


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--calibrate", required=True, type=Path)
    ap.add_argument("--journals", required=True, type=Path)
    ap.add_argument("--repeats", type=int, default=3)
    ap.add_argument("--out", required=True, type=Path)
    a = ap.parse_args()
    tasks = json.loads(a.calibrate.read_text())
    runs = runs_by_task(a.journals)
    short = sorted(t["id"] for t in tasks if len(runs.get(t["id"], [])) != a.repeats)
    if short:
        print(f"refusing: {len(short)} task(s) without exactly {a.repeats} runs: {', '.join(short[:10])}", file=sys.stderr)
        return 1
    kept, all_pass, none_finish = [], 0, 0
    for t in tasks:
        r = runs[t["id"]]
        if informative(r):
            kept.append(t)
        elif r[0] == (True, True):
            all_pass += 1
        else:
            none_finish += 1
    a.out.write_text(json.dumps(kept, indent=1, ensure_ascii=False) + "\n")
    print(f"examined {len(tasks)}; removed {all_pass} (every run finished and passed) and "
          f"{none_finish} (no run finished or passed); measured {len(kept)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
