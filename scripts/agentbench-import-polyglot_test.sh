#!/usr/bin/env bash
# Tests for scripts/agentbench-import-polyglot.py (benchmark design,
# Amendment 2026-11-16, GitHub #650 phase 1), on fixture repositories shaped
# like Aider's polyglot list and two Exercism tracks.
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
IMPORT="$HERE/agentbench-import-polyglot.py"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT
pass=0
fail=0
ok() { echo "PASS: $1"; pass=$((pass + 1)); }
bad() { echo "FAIL: $1"; fail=$((fail + 1)); }
check() { # name command...
  local name=$1
  shift
  if "$@"; then ok "$name"; else bad "$name"; fi
}

repo() { # dir
  git -C "$1" init -q && git -C "$1" -c user.name=t -c user.email=t@e.c add -A &&
    git -C "$1" -c user.name=t -c user.email=t@e.c commit -q -m fixture
}
put() { # path content
  mkdir -p "$(dirname "$1")" && printf '%s' "$2" > "$1"
}

P="$TMP/polyglot"; G="$TMP/go"; Y="$TMP/python"
for ex in go/exercises/practice/leap go/exercises/practice/ledger python/exercises/practice/two-fer; do
  put "$P/$ex/.keep" ''
done
repo "$P"

L="$G/exercises/practice/leap"
put "$L/.meta/config.json" '{"files":{"solution":["leap.go"],"test":["leap_test.go"],"example":[".meta/example.go"],"editor":["defs.go"]}}'
put "$L/.docs/instructions.md" '# Instructions

Is the year a leap year?'
put "$L/leap.go" 'package leap

func IsLeapYear(year int) bool { panic("implement") }
'
put "$L/defs.go" 'package leap

type Year int
'
put "$L/leap_test.go" 'package leap

import "testing"

func TestLeapYears(t *testing.T) {}
'
put "$L/.meta/example.go" 'package leap

func IsLeapYear(year int) bool { return year%4 == 0 && (year%100 != 0 || year%400 == 0) }
'
put "$L/go.mod" 'module leap

go 1.27
'
put "$G/exercises/practice/ledger/.meta/config.json" '{"files":{"solution":["ledger.go"],"test":["ledger_test.go"],"example":[".meta/example.go"]}}'
put "$G/LICENSE" 'MIT License

Copyright (c) 2021 Exercism
'
repo "$G"

T="$Y/exercises/practice/two-fer"
put "$T/.meta/config.json" '{"files":{"solution":["two_fer.py"],"test":["two_fer_test.py"],"example":[".meta/example.py"]}}'
put "$T/.docs/instructions.md" '# Instructions

Say one for you.'
put "$T/two_fer.py" 'def two_fer(name="you"):
    pass
'
put "$T/two_fer_test.py" 'import unittest
from two_fer import two_fer
'
put "$T/.meta/example.py" 'def two_fer(name="you"):
    return f"One for {name}, one for me."
'
repo "$Y"

OUT="$TMP/out"
if python3 -I "$IMPORT" --polyglot "$P" --go "$G" --python "$Y" --out "$OUT" > /dev/null; then
  ok "the importer runs"
else
  bad "the importer failed"
fi

SET="$OUT/polyglot-go-python-v1.json"
n=$(python3 -c 'import json,sys; print(len(json.load(open(sys.argv[1]))))' "$SET" 2>/dev/null)
check "two tasks: the excluded ledger is left out" test "$n" = 2
check "no files for the excluded exercise" test ! -e "$OUT/testdata/polyglot/go/ledger"

S="$OUT/testdata/polyglot/go/leap"
check "the seed holds the stub" grep -q 'panic("implement")' "$S/seed/leap.go"
check "the seed holds the editor file" grep -q 'type Year int' "$S/seed/defs.go"
check "the suite restores the editor file" grep -q 'type Year int' "$S/suite/defs.go"
check "go.mod asks for the image's Go" grep -qx 'go 1.26' "$S/seed/go.mod"
check "Go tests are renamed for the grader" grep -q 'func TestAcceptance_LeapYears(' "$S/suite/zz_acceptance_leap_test.go"
check "the reference is the example under the stub's name" grep -q 'year%400' "$S/reference/leap.go"
check "the seed carries no test" test ! -e "$S/seed/leap_test.go"

Y2="$OUT/testdata/polyglot/python/two-fer"
check "the Python stub is in the seed" test -f "$Y2/seed/two_fer.py"
check "the Python test is in the suite" test -f "$Y2/suite/two_fer_test.py"
check "the Python test is not in the seed" test ! -e "$Y2/seed/two_fer_test.py"

fields() {
  python3 - "$SET" <<'PY'
import json, sys
for t in json.load(open(sys.argv[1])):
    tg = t["targets"][0]
    assert t["seed"] == "testdata/" + tg + "/seed" and t["acceptance"] == "testdata/" + tg + "/suite", t
    assert tg in t["prompt"] and t["tier"] == "exploratory" and t["workflow"] == "dev-pipeline", t
PY
}
check "each task names its target, seed and suite and pins the target in its prompt" fields

check "the MIT notice ships" grep -q 'Copyright (c) 2021 Exercism' "$OUT/testdata/polyglot/NOTICE"
source_pins() {
  python3 -c 'import json,sys; s=json.load(open(sys.argv[1])); assert len(s["go"]["commit"])==40 and "go/ledger" in s["excluded"]' \
    "$OUT/testdata/polyglot/SOURCE.json" 2>/dev/null
}
check "SOURCE.json pins the commits and the exclusions" source_pins

OUT2="$TMP/out2"
python3 -I "$IMPORT" --polyglot "$P" --go "$G" --python "$Y" --out "$OUT2" > /dev/null
check "a second run writes the same files" diff -r "$OUT" "$OUT2"

put "$P/python/exercises/practice/ghost/.keep" ''
git -C "$P" -c user.name=t -c user.email=t@e.c add -A
git -C "$P" -c user.name=t -c user.email=t@e.c commit -q -m ghost
if python3 -I "$IMPORT" --polyglot "$P" --go "$G" --python "$Y" --out "$TMP/out3" > /dev/null 2>&1; then
  bad "an exercise missing from the track was accepted"
else
  ok "an exercise missing from the track is refused"
fi

# --- v3 (benchmark design §12.45.1, GitHub #955): every active exercise of
# each track's config.json, v2's tasks carried verbatim, admission failures
# recorded, a seeded warm-up split by largest remainder.
go_ex() { # dir slug
  local d=$1 slug=$2 pkg=${2//-/}
  put "$d/.meta/config.json" "{\"files\":{\"solution\":[\"$slug.go\"],\"test\":[\"${slug}_test.go\"],\"example\":[\".meta/example.go\"]}}"
  put "$d/.docs/instructions.md" "# Instructions

Solve $slug."
  put "$d/$slug.go" "package $pkg
"
  put "$d/${slug}_test.go" "package $pkg

import \"testing\"

func TestIt(t *testing.T) {}
"
  put "$d/.meta/example.go" "package $pkg
"
  put "$d/go.mod" "module $pkg

go 1.27
"
}
for slug in alpha beta gamma delta oldie; do go_ex "$G/exercises/practice/$slug" "$slug"; done
# An unlisted test file (upstream's resistor-color-tolerance and save-the-cow
# keep their tables in cases_test.go, which config.json does not list).
put "$G/exercises/practice/alpha/cases_test.go" 'package alpha

var testCases = []int{1}
'
# A build-tagged test file (upstream series' first and asktoomuch extras): the
# grader sets no tags, so it is never compiled and is not part of the suite.
put "$G/exercises/practice/alpha/extra_test.go" '//go:build extra

package alpha
'
# The go tool honours a constraint anywhere in the header comment block, and
# a negated one compiles when no tag is set (review 5125 F1).
put "$G/exercises/practice/alpha/late_test.go" '// Copyright upstream.

//go:build extra

package alpha
'
put "$G/exercises/practice/alpha/default_test.go" '//go:build !extra || other

package alpha
'
put "$G/config.json" '{"exercises":{"practice":[
 {"slug":"leap","difficulty":1},{"slug":"ledger","difficulty":2},
 {"slug":"alpha","difficulty":2},{"slug":"beta","difficulty":5},{"slug":"gamma","difficulty":5},
 {"slug":"delta","difficulty":9},{"slug":"oldie","difficulty":3,"status":"deprecated"}]}}'
git -C "$G" -c user.name=t -c user.email=t@e.c add -A && git -C "$G" -c user.name=t -c user.email=t@e.c commit -q -m v3
put "$Y/config.json" '{"exercises":{"practice":[{"slug":"two-fer","difficulty":1}]}}'
git -C "$Y" -c user.name=t -c user.email=t@e.c add -A && git -C "$Y" -c user.name=t -c user.email=t@e.c commit -q -m v3

V2="$TMP/v2.json"
python3 - "$OUT/polyglot-go-python-v1.json" "$V2" <<'PY'
import json, sys
tasks = json.load(open(sys.argv[1]))
for t in tasks:
    if t["id"] == "pg-go-leap":
        t["seed"] = "testdata/polyglot-fixes/go/leap/seed"  # a #956-style corrected seed
json.dump(tasks + [{"id": "pg-go-oldie", "name": "polyglot/go: oldie", "targets": ["polyglot/go/oldie"]}], open(sys.argv[2], "w"))
PY
FAILS="$TMP/admission.json"
printf '%s' '{"pg-go-gamma": "reference fails its suite"}' > "$FAILS"
V3="$TMP/v3"; mkdir -p "$V3"
v3run() { # out
  python3 -I "$IMPORT" --set v3 --go "$G" --python "$Y" --v2 "$V2" --admission-failures "$FAILS" --seed 11 --warmup 2 --out "$1"
}
if v3run "$V3" > /dev/null; then ok "the v3 import runs without the polyglot repository"; else bad "the v3 import failed"; fi
ids() { python3 -c 'import json,sys; print(" ".join(sorted(t["id"] for t in json.load(open(sys.argv[1])))))' "$1"; }
check "v3 holds the active exercises less the exclusion, the deprecated one and the admission failure" \
  test "$(ids "$V3/polyglot-go-python-v3.json")" = "pg-go-alpha pg-go-beta pg-go-delta pg-go-leap pg-python-two-fer"
carried() {
  python3 - "$V2" "$V3/polyglot-go-python-v3.json" <<'PY'
import json, sys
v2 = {t["id"]: t for t in json.load(open(sys.argv[1]))}
v3 = {t["id"]: t for t in json.load(open(sys.argv[2]))}
assert v3["pg-go-leap"] == v2["pg-go-leap"] and v3["pg-python-two-fer"] == v2["pg-python-two-fer"], (v3["pg-go-leap"], v2["pg-go-leap"])
PY
}
check "v2's tasks are carried verbatim, a corrected seed included" carried
check "the deprecated exercise is not imported" test ! -e "$V3/testdata/polyglot/go/oldie"
check "a v2 exercise's files are not rewritten by v3" test ! -e "$V3/testdata/polyglot/go/leap"
check "a new exercise is imported" test -f "$V3/testdata/polyglot/go/alpha/seed/alpha.go"
check "an unlisted Go test file reaches the suite" test -f "$V3/testdata/polyglot/go/alpha/suite/zz_acceptance_cases_test.go"
check "a build-tagged Go test file is not in the suite" test ! -e "$V3/testdata/polyglot/go/alpha/suite/zz_acceptance_extra_test.go"
check "a constraint after a header comment is honoured" test ! -e "$V3/testdata/polyglot/go/alpha/suite/zz_acceptance_late_test.go"
check "a constraint true with no tags set keeps its file" test -f "$V3/testdata/polyglot/go/alpha/suite/zz_acceptance_default_test.go"
check "an unlisted Go test file stays out of the seed" test ! -e "$V3/testdata/polyglot/go/alpha/seed/cases_test.go"
recorded() {
  python3 - "$V3/testdata/polyglot/SOURCE-v3.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1]))
assert s["excluded_by_admission"] == {"pg-go-gamma": "reference fails its suite"}, s
assert "go/ledger" in s["excluded"] and s["split"]["seed"] == 11, s
c = s["counts"]
assert c == {"examined": 8, "deprecated": 1, "excluded_by_hand": 1, "excluded_by_admission": 1, "admitted": 5}, c
PY
}
check "SOURCE-v3.json records the admission failure, the seed and the denominator" recorded
split() {
  python3 - "$V3" <<'PY'
import json, sys
d = sys.argv[1]
w = {t["id"] for t in json.load(open(d + "/polyglot-go-python-v3-warmup.json"))}
c = {t["id"] for t in json.load(open(d + "/polyglot-go-python-v3-calibrate.json"))}
a = {t["id"] for t in json.load(open(d + "/polyglot-go-python-v3.json"))}
assert len(w) == 2 and not (w & c) and (w | c) == a, (w, c)
# 5 admitted in strata go/1-3 {alpha, leap} 2, go/4-7 {beta} 1, go/8-10 {delta} 1, python/1-3 {two-fer} 1:
# quotas 0.8, 0.4, 0.4, 0.4 -> floors 0 -> largest remainders: go/1-3 (0.8), then the 0.4 tie
# broken by stratum name, go/4-7.
s = json.load(open(d + "/testdata/polyglot/SOURCE-v3.json"))["split"]["strata"]
assert {k: v["quota"] for k, v in s.items()} == {"go/1-3": 1, "go/4-7": 1, "go/8-10": 0, "python/1-3": 0}, s
assert "pg-go-beta" in w and len(w & {"pg-go-alpha", "pg-go-leap"}) == 1, w
PY
}
check "the warm-up quotas sum to the warm-up size by largest remainder, ties by stratum name" split
V3B="$TMP/v3b"; mkdir -p "$V3B"; v3run "$V3B" > /dev/null
check "a second v3 run writes the same files" diff -r "$V3" "$V3B"
check "the NOTICE says v3 takes every active exercise" grep -q "v3 takes every active exercise" "$V3/testdata/polyglot/NOTICE"

echo "agentbench-import-polyglot: $pass passed, $fail failed"
[ "$fail" = 0 ]
