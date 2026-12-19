#!/usr/bin/env python3
"""issue_datapoints.py: time to market and spend for one issue (GitHub #1179).

Design: https://docs.vornik.io

    issue-datapoints.sh N [--post] [--json]
    issue-datapoints.sh --release TAG [--post]

Reads the clock ledger (scripts/issue-clock.sh), the Claude Code transcripts
of the sessions it names, the price table, git and GitHub (through gh), and
Vornik's companion `status` for delegated tasks. Standard library only.
"""

import argparse
import glob
import json
import os
import re
import subprocess
import sys
import urllib.request
from datetime import datetime, timezone

HERE = os.path.dirname(os.path.abspath(__file__))
TOKEN_CLASSES = ("input", "output", "cache_read", "cache_write_5m", "cache_write_1h")
TASK_ID = re.compile(r"\btask_\d{14}_[0-9a-f]{16}\b")


def ts(s):
    """Parse an ISO 8601 UTC timestamp."""
    return datetime.fromisoformat(s.replace("Z", "+00:00"))


# --- the clock -------------------------------------------------------------

def load_ledger(path):
    rows = []
    if not path or not os.path.exists(path):
        return rows
    with open(path, encoding="utf-8") as f:
        for line in f:
            parts = line.rstrip("\n").split("\t")
            if len(parts) != 4:
                continue
            rows.append((ts(parts[0]), parts[1], parts[2], parts[3]))
    rows.sort(key=lambda r: r[0])
    return rows


def active_issue(ledger, session, when):
    """The issue on the newest ledger line of session at or before when."""
    cur = None
    for t, s, ev, n in ledger:
        if s != session or t > when:
            continue
        cur = n if ev in ("start", "switch") else None
    return cur


def intervals(ledger, issue):
    """(start, end) intervals in which issue was active, per session; an
    open interval ends at None."""
    out = []
    by_session = {}
    for t, s, ev, n in ledger:
        by_session.setdefault(s, []).append((t, ev, n))
    for s, rows in by_session.items():
        open_at = None
        for t, ev, n in rows:
            if open_at is not None:
                out.append((open_at, t))
                open_at = None
            if ev in ("start", "switch") and n == issue:
                open_at = t
        if open_at is not None:
            out.append((open_at, None))
    return out


# --- transcripts -----------------------------------------------------------

def transcript_path(root, session):
    hits = glob.glob(os.path.join(root, "*", session + ".jsonl"))
    return hits[0] if hits else None


def calls_and_tasks(path):
    """Model calls (once per message id) and delegated task ids, each with
    its timestamp. A reply with several content blocks is written as several
    lines repeating one message id and its usage (design §2)."""
    calls, tasks, seen = [], [], set()
    with open(path, encoding="utf-8") as f:
        for line in f:
            try:
                d = json.loads(line)
            except ValueError:
                continue
            t = d.get("timestamp")
            if not t:
                continue
            m = d.get("message") if isinstance(d.get("message"), dict) else None
            if m and isinstance(m.get("usage"), dict):
                mid = m.get("id") or d.get("requestId")
                if mid and mid not in seen:
                    seen.add(mid)
                    calls.append((ts(t), m.get("model") or "", m["usage"]))
            if d.get("type") == "user" and m:
                for tid in TASK_ID.findall(json.dumps(m.get("content", ""))):
                    tasks.append((ts(t), tid))
    return calls, tasks


def token_classes(usage):
    cc = usage.get("cache_creation") or {}
    w5 = cc.get("ephemeral_5m_input_tokens")
    w1 = cc.get("ephemeral_1h_input_tokens")
    if w5 is None and w1 is None:
        w5, w1 = usage.get("cache_creation_input_tokens", 0), 0
    return {
        "input": usage.get("input_tokens", 0) or 0,
        "output": usage.get("output_tokens", 0) or 0,
        "cache_read": usage.get("cache_read_input_tokens", 0) or 0,
        "cache_write_5m": w5 or 0,
        "cache_write_1h": w1 or 0,
    }


def load_prices(path):
    prices = {}
    with open(path, encoding="utf-8") as f:
        for line in f:
            if not line.strip() or line.startswith("#"):
                continue
            p = line.split()
            prices[p[0]] = dict(zip(TOKEN_CLASSES, (float(x) for x in p[1:6])))
    return prices


def spend(ledger, issue, root, prices):
    """Claude Code tokens and estimated cost attributed to issue, the task
    ids delegated while it was active, and the denominator."""
    tokens = {c: 0 for c in TOKEN_CLASSES}
    cost, unpriced = 0.0, set()
    calls_seen = calls_issue = 0
    tasks = []
    sessions = sorted({s for _, s, _, n in ledger if n == issue})
    missing = []
    for s in sessions:
        path = transcript_path(root, s)
        if not path:
            missing.append(s)
            continue
        calls, tids = calls_and_tasks(path)
        calls_seen += len(calls)
        for t, model, usage in calls:
            if active_issue(ledger, s, t) != issue:
                continue
            calls_issue += 1
            tc = token_classes(usage)
            for c in TOKEN_CLASSES:
                tokens[c] += tc[c]
            if model in prices:
                cost += sum(tc[c] * prices[model][c] for c in TOKEN_CLASSES) / 1e6
            elif any(tc.values()):
                unpriced.add(model)
        for t, tid in tids:
            if active_issue(ledger, s, t) == issue and tid not in tasks:
                tasks.append(tid)
    return {
        "sessions": sessions, "sessions_missing": missing,
        "calls_read": calls_seen, "calls_attributed": calls_issue,
        "tokens": tokens, "cost_usd": round(cost, 2), "unpriced_models": sorted(unpriced),
        "tasks": tasks,
    }


# --- GitHub and git --------------------------------------------------------

def gh_json(args):
    gh = os.environ.get("GH", "gh")
    out = subprocess.run([gh, "api"] + args, capture_output=True, text=True)
    if out.returncode != 0:
        return None
    try:
        return json.loads(out.stdout)
    except ValueError:
        return None


def git(args, gitdir):
    out = subprocess.run(["git", "-C", gitdir] + args, capture_output=True, text=True)
    return out.stdout if out.returncode == 0 else ""


def work_started(ledger, issue, repo):
    for t, _, ev, n in ledger:
        if ev == "start" and n == issue:
            return t, "ledger"
    comments = gh_json([f"repos/{repo}/issues/{issue}/comments", "--paginate"]) or []
    starts = [ts(c["created_at"]) for c in comments if (c.get("body") or "").startswith("Work started ")]
    return (min(starts), "issue comment") if starts else (None, None)


def closed_by(issue, repo, gitdir, branch):
    """The timeline close event's commit, else the newest commit on the
    default branch naming #N in its subject and older than the close. A
    commit after the close never counts (design §4)."""
    info = gh_json([f"repos/{repo}/issues/{issue}"]) or {}
    closed_at = info.get("closed_at")
    if not closed_at:
        return None, None
    events = gh_json([f"repos/{repo}/issues/{issue}/timeline", "--paginate"]) or []
    for e in events:
        if e.get("event") == "closed" and e.get("commit_id"):
            return e["commit_id"], ts(closed_at)
    log = git(["log", branch, "--format=%H\t%cI\t%s", "--until", closed_at], gitdir)
    pat = re.compile(r"#%s\b" % re.escape(issue))
    for line in log.splitlines():
        sha, when, subject = line.split("\t", 2)
        if pat.search(subject) and ts(when) <= ts(closed_at):
            return sha, ts(closed_at)
    return None, ts(closed_at)


def shipped_in(sha, repo, gitdir):
    """Among the published releases whose tag contains sha, the one
    published first."""
    best = None
    for tag in git(["tag", "--contains", sha], gitdir).split():
        rel = gh_json([f"repos/{repo}/releases/tags/{tag}"])
        if not rel or rel.get("draft") or not rel.get("published_at"):
            continue
        at = ts(rel["published_at"])
        if best is None or at < best[1]:
            best = (tag, at)
    return best


# --- Vornik ----------------------------------------------------------------

def vornik_spent(task_ids):
    """Sum of spent_usd over tasks, via the companion status tool. Returns
    (total, priced, unavailable)."""
    url = os.environ.get("VORNIK_URL", "http://localhost:8080").rstrip("/") + "/api/v1/mcp/companion"
    token = os.environ.get("VORNIK_COMPANION_TOKEN", "")
    total, priced, missing = 0.0, 0, []
    for tid in task_ids:
        body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "tools/call",
                           "params": {"name": "status", "arguments": {"task_id": tid}}}).encode()
        req = urllib.request.Request(url, data=body, method="POST", headers={
            "Content-Type": "application/json", "Authorization": "Bearer " + token})
        try:
            with urllib.request.urlopen(req, timeout=15) as r:
                res = json.loads(r.read(1 << 20))
            inner = json.loads(res["result"]["content"][0]["text"])
            total += float(inner["spent_usd"])
            priced += 1
        except Exception:  # unreachable, refused, or a daemon without spent_usd
            missing.append(tid)
    return round(total, 2), priced, missing


# --- the report ------------------------------------------------------------

def hours(a, b):
    return round((b - a).total_seconds() / 3600, 1)


def datapoints(issue, opts):
    ledger = load_ledger(opts.ledger)
    prices = load_prices(opts.prices)
    started, start_src = work_started(ledger, issue, opts.repo)
    sp = spend(ledger, issue, opts.transcripts, prices)
    active = 0.0
    now = datetime.now(timezone.utc)
    for a, b in intervals(ledger, issue):
        active += ((b or now) - a).total_seconds() / 3600
    sha, closed_at = closed_by(issue, opts.repo, opts.gitdir, opts.branch)
    rel = shipped_in(sha, opts.repo, opts.gitdir) if sha else None
    if started and rel:
        ttm, why = hours(started, rel[1]), ""
    else:
        ttm = None
        why = "no start recorded" if not started else "not closed" if not closed_at else \
            "no closing commit found" if not sha else "not in a published release yet"
    vtotal, vpriced, vmissing = vornik_spent(sp["tasks"]) if (sp["tasks"] and not opts.offline) else (0.0, 0, list(sp["tasks"]))
    return {
        "issue": int(issue), "work_started": started.isoformat() if started else None,
        "start_source": start_src, "active_hours": round(active, 1),
        "closed_by": sha, "shipped_in": rel[0] if rel else None,
        "shipped_at": rel[1].isoformat() if rel else None,
        "time_to_market_hours": ttm, "time_to_market_missing": why,
        "claude": sp, "vornik": {"tasks": len(sp["tasks"]), "priced": vpriced,
                                 "unpriced": vmissing, "spent_usd": vtotal},
    }


def render(d):
    c, v, t = d["claude"], d["vornik"], d["claude"]["tokens"]
    ttm = f"{d['time_to_market_hours']} h ({round(d['time_to_market_hours'] / 24, 1)} days)" \
        if d["time_to_market_hours"] is not None else f"not measurable: {d['time_to_market_missing']}"
    lines = [
        "**Issue datapoints** (scripts/issue-datapoints.sh, tenets §12)",
        "",
        "| | |", "|---|---|",
        f"| Work started | {d['work_started'] or 'not recorded'} ({d['start_source'] or 'no source'}) |",
        f"| Active time | {d['active_hours']} h |",
        f"| Shipped in | {d['shipped_in'] or 'not yet'}{' at ' + d['shipped_at'] if d['shipped_at'] else ''} |",
        f"| Time to market | {ttm} |",
        f"| Claude Code tokens | input {t['input']:,}; output {t['output']:,}; cache read {t['cache_read']:,}; "
        f"cache write {t['cache_write_5m'] + t['cache_write_1h']:,} |",
        f"| Claude Code cost | ${c['cost_usd']:,.2f}, estimated at list price (not an invoice)"
        f"{'; unpriced models: ' + ', '.join(c['unpriced_models']) if c['unpriced_models'] else ''} |",
        f"| Vornik spend | ${v['spent_usd']:,.2f} over {v['priced']} of {v['tasks']} delegated tasks"
        f"{' (' + str(len(v['unpriced'])) + ' without a cost)' if v['unpriced'] else ''} |",
        f"| Examined | {len(c['sessions'])} session(s), {c['calls_read']:,} calls read, "
        f"{c['calls_attributed']:,} attributed to this issue"
        f"{'; transcripts missing: ' + str(len(c['sessions_missing'])) if c['sessions_missing'] else ''} |",
    ]
    return "\n".join(lines)


def release_issues(tag, gitdir):
    prev = git(["describe", "--tags", "--abbrev=0", tag + "^"], gitdir).strip()
    rng = f"{prev}..{tag}" if prev else tag
    found = []
    for n in re.findall(r"#(\d+)", git(["log", rng, "--format=%s%n%b"], gitdir)):
        if n not in found:
            found.append(n)
    return prev, found


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("issue", nargs="?")
    ap.add_argument("--release")
    ap.add_argument("--post", action="store_true")
    ap.add_argument("--json", action="store_true")
    ap.add_argument("--offline", action="store_true", help="skip Vornik")
    ap.add_argument("--repo", default=os.environ.get("ISSUE_CLOCK_REPO", "EaseIT-cz/vornik"))
    ap.add_argument("--gitdir", default=".")
    ap.add_argument("--branch", default="origin/main")
    ap.add_argument("--ledger", default=os.environ.get("ISSUE_CLOCK_LEDGER"))
    ap.add_argument("--transcripts", default=os.path.expanduser("~/.claude/projects"))
    ap.add_argument("--prices", default=os.path.join(HERE, "issue-datapoints-prices.tsv"))
    opts = ap.parse_args(argv)
    if not opts.ledger:
        common = git(["rev-parse", "--git-common-dir"], opts.gitdir).strip()
        opts.ledger = os.path.join(opts.gitdir, common, "vornik-issue-clock.tsv") if common else None
    issues = [opts.issue] if opts.issue else []
    if opts.release:
        _, issues = release_issues(opts.release, opts.gitdir)
    if not issues:
        ap.error("name an issue or --release TAG")
    results = []
    for n in issues:
        d = datapoints(n, opts)
        if opts.release and d["shipped_in"] != opts.release:
            continue  # named in the range but shipped elsewhere, or still open
        results.append(d)
        if opts.post and d["work_started"]:
            gh = os.environ.get("GH", "gh")
            subprocess.run([gh, "issue", "comment", n, "-R", opts.repo, "--body", render(d)], check=True,
                           capture_output=True)
    if opts.json:
        print(json.dumps(results if opts.release else results[0], indent=1, default=str))
    else:
        for d in results:
            print(f"#{d['issue']}\n{render(d)}\n")
        if opts.release:
            clocked = [d for d in results if d["work_started"]]
            print(f"{opts.release}: {len(results)} issues shipped; {len(clocked)} clocked "
                  f"(the rest have no start and are not measured)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
