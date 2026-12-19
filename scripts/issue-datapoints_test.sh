#!/usr/bin/env bash
# issue-datapoints_test.sh — attribution, pricing and the release mapping of
# scripts/issue_datapoints.py (GitHub #1179; design §7). Expected numbers are
# computed by hand in the comments below.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT

# Ledger: session s1 works #7, then #8, then #7 again, then stops; s2 works #7.
cat > "$tmp/ledger.tsv" <<'L'
2026-12-17T10:00:00Z	s1	start	7
2026-12-17T10:10:00Z	s2	switch	7
2026-12-17T10:20:00Z	s1	start	8
2026-12-17T10:40:00Z	s1	switch	7
2026-12-17T10:50:00Z	s2	stop	
2026-12-17T11:00:00Z	s1	stop	
L

# Transcripts in two project folders. c1 is written twice (two content
# blocks, one message id) and must count once.
mkdir -p "$tmp/projects/a" "$tmp/projects/b"
python3 - "$tmp/projects" <<'PY'
import json,sys
root=sys.argv[1]
def call(t,mid,model,**u): return {"timestamp":t,"type":"assistant","message":{"id":mid,"model":model,"usage":u}}
def result(t,text): return {"timestamp":t,"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":text}]}}
s1=[
 call("2026-12-17T09:59:00Z","c0","claude-opus-5-5",output_tokens=777),          # before any line: unattributed
 call("2026-12-17T10:05:00Z","c1","claude-opus-5-5",input_tokens=100,output_tokens=1000,cache_read_input_tokens=1000000,
      cache_creation_input_tokens=1000,cache_creation={"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":1000}),
 call("2026-12-17T10:05:00Z","c1","claude-opus-5-5",input_tokens=100,output_tokens=1000,cache_read_input_tokens=1000000,
      cache_creation_input_tokens=1000,cache_creation={"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":1000}),
 result("2026-12-17T10:06:00Z","task_id: task_20261217100600_0123456789abcdef"),   # delegated for #7
 call("2026-12-17T10:25:00Z","c2","claude-opus-5-5",output_tokens=500),            # #8
 result("2026-12-17T10:30:00Z","task_id: task_20261217103000_fedcba9876543210"),   # delegated for #8
 call("2026-12-17T10:45:00Z","c3","claude-x-unknown",output_tokens=10),           # #7, unpriced
 call("2026-12-17T11:05:00Z","c4","claude-opus-5-5",output_tokens=999),           # after stop: unattributed
]
s2=[call("2026-12-17T10:15:00Z","c5","claude-sonnet-5-5",output_tokens=2000)]     # #7
for d,name,rows in (("a","s1",s1),("b","s2",s2)):
    with open(f"{root}/{d}/{name}.jsonl","w") as f:
        for r in rows: f.write(json.dumps(r)+"\n")
PY

# A repository: A fixes #7 before its close; B is a follow-up after it.
# Tag 2026.12.5 is on A, 2026.12.6 on B (it contains both).
g="$tmp/repo"; git init -q -b main "$g"
c() { GIT_AUTHOR_DATE=$1 GIT_COMMITTER_DATE=$1 git -C "$g" -c user.name=t -c user.email=t@t commit -q --allow-empty -m "$2"; }
c 2026-12-18T12:00:00Z "fix: #7 the fix"; A=$(git -C "$g" rev-parse HEAD); git -C "$g" tag 2026.12.5
c 2026-12-20T12:00:00Z "chore: a follow-up for #7"; B=$(git -C "$g" rev-parse HEAD); git -C "$g" tag 2026.12.6

# A fake gh answering the GitHub API from a table.
mkdir -p "$tmp/bin"
cat > "$tmp/answers.json" <<J
{"repos/o/r/issues/7": {"closed_at": "2026-12-19T00:00:00Z"},
 "repos/o/r/issues/7/timeline": [{"event": "closed", "commit_id": null}],
 "repos/o/r/issues/7/comments": [],
 "repos/o/r/issues/8": {"closed_at": "2026-12-21T00:00:00Z"},
 "repos/o/r/issues/8/timeline": [{"event": "closed", "commit_id": "$B"}],
 "repos/o/r/issues/8/comments": [],
 "repos/o/r/releases/tags/2026.12.5": {"published_at": "2026-12-19T09:00:00Z", "draft": false},
 "repos/o/r/releases/tags/2026.12.6": {"published_at": "2026-12-21T09:00:00Z", "draft": false}}
J
cat > "$tmp/bin/gh" <<'GH'
#!/usr/bin/env python3
import json,os,sys
a=sys.argv[1:]
if a and a[0]=="api":
    t=json.load(open(os.environ["FAKE_ANSWERS"]))
    if a[1] in t: print(json.dumps(t[a[1]])); sys.exit(0)
    sys.exit(1)
with open(os.environ["FAKE_GH_LOG"],"a") as f: f.write(" ".join(a)+"\n")
GH
chmod +x "$tmp/bin/gh"
export GH="$tmp/bin/gh" FAKE_ANSWERS="$tmp/answers.json" FAKE_GH_LOG="$tmp/gh.log"

run() { python3 -I "$here/issue_datapoints.py" "$1" --json --offline --repo o/r --gitdir "$g" --branch main \
	--ledger "$tmp/ledger.tsv" --transcripts "$tmp/projects" --prices "$here/issue-datapoints-prices.tsv"; }
run 7 > "$tmp/7.json"; run 8 > "$tmp/8.json"

python3 - "$tmp/7.json" "$tmp/8.json" "$A" "$B" <<'PY'
import json,sys
d7,d8=json.load(open(sys.argv[1])),json.load(open(sys.argv[2])); A,B=sys.argv[3],sys.argv[4]
fail=0
def check(name,got,want):
    global fail
    ok=got==want; fail|=not ok
    print(("ok   " if ok else "FAIL ")+name+("" if ok else f": got {got!r}, want {want!r}"))
c=d7["claude"]
# #7: c1 (once) + c3 + c5. Output 1000+10+2000; input 100; cache read 1,000,000; 1h write 1000.
check("tokens per class, a repeated message counted once", c["tokens"],
      {"input":100,"output":3010,"cache_read":1000000,"cache_write_5m":0,"cache_write_1h":1000})
# Opus c1: 100*4 + 1000*20 + 1e6*0.20 + 1000*8 = 228,400 per 1e6 = 0.2284; Sonnet c5: 2000*10 = 0.02.
check("cost at list price", c["cost_usd"], 0.25)
check("an unknown model is reported unpriced, not priced at zero", c["unpriced_models"], ["claude-x-unknown"])
# Calls read: s1 has c0..c4 (5 ids), s2 has c5: 6. Attributed to #7: c1, c3, c5.
check("denominator", (c["calls_read"], c["calls_attributed"]), (6, 3))
check("a delegation is attributed to the active issue", c["tasks"], ["task_20261217100600_0123456789abcdef"])
# Active: s1 10:00-10:20 and 10:40-11:00, s2 10:10-10:50 = 80 minutes.
check("active time across sessions", d7["active_hours"], 1.3)
check("a manual close falls back to the commit before it, not the follow-up after", d7["closed_by"], A)
check("the first published release containing it", d7["shipped_in"], "2026.12.5")
# 2026-12-17T10:00 to 2026-12-19T09:00 = 47 h.
check("time to market", d7["time_to_market_hours"], 47.0)
check("a close by commit uses the timeline's commit", d8["closed_by"], B)
check("#8 shipped in the release that contains its commit", d8["shipped_in"], "2026.12.6")
# 2026-12-17T10:20 to 2026-12-21T09:00 = 94 h 40 min.
check("#8 time to market", d8["time_to_market_hours"], 94.7)
check("#8 output tokens", d8["claude"]["tokens"]["output"], 500)
sys.exit(fail)
PY
