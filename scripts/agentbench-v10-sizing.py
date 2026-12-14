#!/usr/bin/env python3
"""v10 sizing (benchmark design §12.45.2; usage: agentbench-v10-sizing.py CALIB_JOURNALS_DIR MEASURE.json TWOX2_RUNS_DIR): within-task run variance from
the v3 calibration journals (measured set only, 3 repeats), between-task
effect variance from the 2x2 study's arms A and B (v1 measure set, 3 repeats),
as v9 derived its sigmaD. Endpoints: finish (journal succeeded) and pass
(acceptance outcome passed)."""
import json, glob, math, statistics as st, sys
from collections import defaultdict
cal_dir, measure, twox2 = sys.argv[1], sys.argv[2], sys.argv[3]
with open(measure) as fh:
    mids = {t["id"] for t in json.load(fh)}
def runs(globpat):
    r = defaultdict(list)
    for f in sorted(glob.glob(globpat)):
        if f.endswith("-tasks.json"): continue
        with open(f) as fh:
            task_runs = json.load(fh)["taskRuns"]
        for x in task_runs:
            r[x["taskId"]].append((int(bool(x["succeeded"])), int((x.get("acceptance") or {}).get("outcome") == "passed")))
    return r
cal = runs(cal_dir + "/*-taskbatch-*.json")
cal = {k: v for k, v in cal.items() if k in mids}
def within(rr, i):  # pooled unbiased within-task variance of one run
    vs = [st.variance([x[i] for x in v]) for v in rr.values() if len(v) >= 2]
    return sum(vs) / len(vs), len(vs)
A = runs(twox2 + "/A/measure/*.json"); B = runs(twox2 + "/B/measure/*.json")
common = sorted(set(A) & set(B))
out = {"measured_tasks": len(cal), "calib_runs": sum(len(v) for v in cal.values())}
for name, i in (("finish", 0), ("pass", 1)):
    wv, n = within(cal, i)
    mean = st.mean(x[i] for v in cal.values() for x in v)
    d = [st.mean(x[i] for x in B[t]) - st.mean(x[i] for x in A[t]) for t in common]
    sd_d2x2 = st.stdev(d)
    wA, _ = within({t: A[t] for t in common}, i); wB, _ = within({t: B[t] for t in common}, i)
    reps = st.mean(len(A[t]) for t in common)
    between = max(sd_d2x2 ** 2 - (wA + wB) / reps, 0.0)
    sd3 = math.sqrt(between + 2 * wv / 3)
    out[name] = {"calib_mean": round(mean, 4), "within_var_v3": round(wv, 4), "cells": n,
                 "twox2_tasks": len(common), "twox2_sd_d": round(sd_d2x2, 4), "between_var": round(between, 4),
                 "sd_d_3rep": round(sd3, 4)}
    for alpha, z in ((0.05, 1.96), (0.025, 2.2414)):
        m = len(cal)
        out[name][f"mde_a{alpha}_m{m}"] = round((z + 0.8416) * sd3 / math.sqrt(m), 4)
        out[name][f"pairs_10pt_a{alpha}"] = math.ceil(((z + 0.8416) * sd3 / 0.10) ** 2)
print(json.dumps(out, indent=1))
