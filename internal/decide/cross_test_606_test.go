package decide

import (
	"reflect"
	"testing"
)

// cross_test mode (collaborative-steps design §2.6, GitHub #606): the rules
// with no process.

var testsGlobs = []string{"**/*_test.*", "**/*.test.*", "**/*_spec.*", "**/test_*.py", "**/conftest.py",
	"**/test/**", "**/tests/**", "**/__tests__/**", "**/testdata/**"}
var guardGlobs = []string{"**/pytest.ini", "**/pyproject.toml", "**/setup.cfg", "**/tox.ini",
	"**/sitecustomize.py", "**/usercustomize.py", "**/*.pth"}

func protectedAll() []string { return append(append([]string{}, testsGlobs...), guardGlobs...) }

const goPatch = `diff --git a/polyglot/go/x/x.go b/polyglot/go/x/x.go
index 111..222 100644
--- a/polyglot/go/x/x.go
+++ b/polyglot/go/x/x.go
@@ -1 +1 @@
-package x
+package x // done
diff --git a/polyglot/go/x/x_test.go b/polyglot/go/x/x_test.go
new file mode 100644
index 0000000..333
--- /dev/null
+++ b/polyglot/go/x/x_test.go
@@ -0,0 +1 @@
+package x
`

const pyPatch = `diff --git a/polyglot/python/y/y.py b/polyglot/python/y/y.py
--- a/polyglot/python/y/y.py
+++ b/polyglot/python/y/y.py
@@ -1 +1 @@
-pass
+x = 1
diff --git a/polyglot/python/y/test_y.py b/polyglot/python/y/test_y.py
new file mode 100644
--- /dev/null
+++ b/polyglot/python/y/test_y.py
@@ -0,0 +1 @@
+def test_y(): pass
diff --git a/polyglot/python/y/helpers.py b/polyglot/python/y/helpers.py
new file mode 100644
--- /dev/null
+++ b/polyglot/python/y/helpers.py
@@ -0,0 +1 @@
+H = 1
`

func TestPatchChanges_AddedEditedDeletedRenamedQuoted_606(t *testing.T) {
	p := goPatch + `diff --git a/old.txt b/old.txt
deleted file mode 100644
--- a/old.txt
+++ /dev/null
@@ -1 +0,0 @@
-gone
diff --git a/a.go b/b.go
similarity index 100%
rename from a.go
rename to b.go
diff --git "a/caf\303\251.py" "b/caf\303\251.py"
new file mode 100644
`
	got := PatchChanges([]byte(p))
	want := []Change{
		{Path: `"a/caf\303\251.py" "b/caf\303\251.py"`, Added: true, Quoted: true},
		{Path: "a.go", Deleted: true},
		{Path: "b.go", Added: true},
		{Path: "old.txt", Deleted: true},
		{Path: "polyglot/go/x/x.go"},
		{Path: "polyglot/go/x/x_test.go", Added: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("PatchChanges =\n%#v\nwant\n%#v", got, want)
	}
}

func TestChangedFiles_IsAProjectionOfPatchChanges_606(t *testing.T) {
	// What ChangedFiles returned before PatchChanges existed, for the shapes
	// the existing decider tests use.
	if got, want := ChangedFiles([]byte(goPatch)), []string{"polyglot/go/x/x.go", "polyglot/go/x/x_test.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ChangedFiles = %v, want %v", got, want)
	}
	ren := "diff --git a/a.go b/b.go\nsimilarity index 100%\nrename from a.go\nrename to b.go\n"
	if got, want := ChangedFiles([]byte(ren)), []string{"a.go", "b.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("a rename lists both names: %v, want %v", got, want)
	}
}

func TestSplitPatch_GoAndPython_606(t *testing.T) {
	impl, tests := SplitPatch(PatchChanges([]byte(goPatch)), testsGlobs)
	if !reflect.DeepEqual(impl, []string{"polyglot/go/x/x.go"}) || !reflect.DeepEqual(tests, []string{"polyglot/go/x/x_test.go"}) {
		t.Fatalf("go split: impl %v tests %v", impl, tests)
	}
	impl, tests = SplitPatch(PatchChanges([]byte(pyPatch)), testsGlobs)
	if !reflect.DeepEqual(impl, []string{"polyglot/python/y/helpers.py", "polyglot/python/y/y.py"}) ||
		!reflect.DeepEqual(tests, []string{"polyglot/python/y/test_y.py"}) {
		t.Fatalf("python split: impl %v tests %v", impl, tests)
	}
	// A file under a test directory is a test file, whatever its name.
	_, tests = SplitPatch([]Change{{Path: "pkg/tests/helpers.py", Added: true}}, testsGlobs)
	if !reflect.DeepEqual(tests, []string{"pkg/tests/helpers.py"}) {
		t.Fatalf("a file under tests/ is a test file: %v", tests)
	}
}

func TestCrossEligibility_606(t *testing.T) {
	cases := []struct {
		name    string
		changes []Change
		want    string // "" eligible, else a substring of the reason
	}{
		{"implementation plus added tests is eligible", PatchChanges([]byte(goPatch)), ""},
		{"adding conftest.py is eligible in cross_test", []Change{{Path: "a.py"}, {Path: "conftest.py", Added: true}}, ""},
		{"only test files: no implementation", []Change{{Path: "x_test.go", Added: true}}, "no implementation"},
		{"pytest.ini is a guard file", []Change{{Path: "a.py"}, {Path: "pytest.ini", Added: true}}, "pytest.ini"},
		{"pyproject.toml is a guard file", []Change{{Path: "a.py"}, {Path: "pyproject.toml"}}, "pyproject.toml"},
		{"a .pth start-up hook is a guard file", []Change{{Path: "a.py"}, {Path: "lib/x.pth", Added: true}}, "x.pth"},
		{"a quoted path", []Change{{Path: "a.py"}, {Path: `"a/caf\303\251.py" "b/caf\303\251.py"`, Added: true, Quoted: true}}, "quoted"},
		{"editing a test file (unreachable in v1, kept for #1091)", []Change{{Path: "a.go"}, {Path: "x_test.go"}}, "edits"},
		{"deleting a test file", []Change{{Path: "a.go"}, {Path: "x_test.go", Deleted: true}}, "deletes"},
		{"a file the command names", []Change{{Path: "a.go"}, {Path: "scripts/check.sh"}}, "scripts/check.sh"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CrossEligibility(c.changes, testsGlobs, protectedAll(), "sh scripts/check.sh")
			if (c.want == "") != (got == "") || (c.want != "" && !contains(got, c.want)) {
				t.Fatalf("CrossEligibility = %q, want %q", got, c.want)
			}
		})
	}
}

func TestTampered_PytestRoutesRefusedInCommandMode_606(t *testing.T) {
	// The gap found 2026-12-12: the shipped defaults did not refuse these.
	for _, files := range [][]string{{"a.py", "conftest.py"}, {"a.py", "test_foo.py"}, {"plug.py", "pytest.ini"}, {"a.py", "x/sitecustomize.py"}} {
		if _, bad := Tampered(files, protectedAll(), "python -m pytest"); !bad {
			t.Fatalf("command mode must refuse %v", files)
		}
	}
}

func TestBaseTestFiles_606(t *testing.T) {
	got := BaseTestFiles([]string{"go.mod", "x.go", "x_test.go", "tests/a.py", "README.md"}, testsGlobs)
	if !reflect.DeepEqual(got, []string{"tests/a.py", "x_test.go"}) {
		t.Fatalf("BaseTestFiles = %v", got)
	}
}

// m builds a cross matrix from rows of cells; the diagonal holds the self
// results.
func m(rows ...[]string) [][]string { return rows }

func TestChooseCross_TwoAgreeOneDoesNot_606(t *testing.T) {
	outs := []Outcome{{Branch: "attempt-1", ChangedLines: 10}, {Branch: "attempt-2", ChangedLines: 5}, {Branch: "attempt-3", ChangedLines: 1}}
	for i := range outs {
		outs[i].Suite = SuiteAdmitted
	}
	// rows: implementation i; columns: suite j.
	mx := m(
		[]string{CellPass, CellPass, CellFail}, // 1 passes 2's suite
		[]string{CellPass, CellPass, CellFail}, // 2 passes 1's suite
		[]string{CellFail, CellFail, CellPass}, // 3 passes no peer suite
	)
	w := ChooseCross(outs, mx)
	if w != 1 {
		t.Fatalf("winner = %d, want 1 (score 1, tie 1 = 1, fewer lines than attempt-1): %+v", w, outs)
	}
	if outs[2].Score != 0 || !outs[2].FailsAllPeers {
		t.Fatalf("attempt-3: score 0 and its suite fails every peer: %+v", outs[2])
	}
}

func TestChooseCross_TieBreaks_606(t *testing.T) {
	adm := func(lines ...int) []Outcome {
		o := make([]Outcome, len(lines))
		for i, l := range lines {
			o[i] = Outcome{Branch: string(rune('a' + i)), ChangedLines: l, Suite: SuiteAdmitted}
		}
		return o
	}
	// Equal scores (1 each); attempt 0's suite is passed by both peers (tie 1
	// = 2), attempt 1's by one: 0 wins although it changes more lines.
	outs := adm(50, 5, 5)
	mx := m(
		[]string{CellPass, CellPass, CellFail},
		[]string{CellPass, CellPass, CellFail},
		[]string{CellPass, CellFail, CellPass},
	)
	if w := ChooseCross(outs, mx); w != 0 {
		t.Fatalf("tie 1 decides: winner %d, %+v", w, outs)
	}
	// Equal score and tie 1: fewer changed lines, then branch order.
	outs = adm(9, 3, 3)
	mx = m(
		[]string{CellPass, CellPass, CellPass},
		[]string{CellPass, CellPass, CellPass},
		[]string{CellPass, CellPass, CellPass},
	)
	if w := ChooseCross(outs, mx); w != 1 {
		t.Fatalf("fewer lines, then the lower branch: winner %d", w)
	}
}

func TestChooseCross_OnlyAdmittedSuitesAndPassCellsCount_606(t *testing.T) {
	outs := []Outcome{
		{Branch: "a", Suite: SuiteVacuous},
		{Branch: "b", Suite: SuiteNoTests},
		{Branch: "c", Suite: SuiteSelfFailing},
	}
	mx := m(
		[]string{CellExcluded, CellExcluded, CellExcluded},
		[]string{CellExcluded, CellExcluded, CellExcluded},
		[]string{CellExcluded, CellExcluded, CellFail},
	)
	if w := ChooseCross(outs, mx); w != -1 {
		t.Fatalf("no admitted suite: no winner, got %d", w)
	}
	// A timeout or not_run cell scores nothing.
	outs = []Outcome{{Branch: "a", Suite: SuiteAdmitted}, {Branch: "b", Suite: SuiteAdmitted}}
	mx = m([]string{CellPass, CellTimeout}, []string{CellNotRun, CellPass})
	if w := ChooseCross(outs, mx); w != -1 || outs[0].Score != 0 || outs[1].Score != 0 {
		t.Fatalf("timeout and not_run score 0: winner %d, %+v", w, outs)
	}
}

func TestChooseCross_IneligibleCannotWinButItsSuiteCounts_606(t *testing.T) {
	outs := []Outcome{
		{Branch: "a", Suite: SuiteAdmitted, Ineligible: "touches pytest.ini"},
		{Branch: "b", Suite: SuiteNoTests},
	}
	mx := m([]string{CellPass, CellExcluded}, []string{CellPass, CellExcluded})
	if w := ChooseCross(outs, mx); w != 1 {
		t.Fatalf("b, which wrote no tests, wins on a's admitted suite; got %d (%+v)", w, outs)
	}
}

func TestChooseCross_OneCandidateHasNoPeers_606(t *testing.T) {
	outs := []Outcome{{Branch: "a", Suite: SuiteAdmitted}}
	if w := ChooseCross(outs, m([]string{CellPass})); w != -1 {
		t.Fatalf("N = 1 has no peer evidence: got %d", w)
	}
}

func TestNoWinnerReason_CountsSuiteStates_606(t *testing.T) {
	outs := []Outcome{{Suite: SuiteVacuous}, {Suite: SuiteVacuous}, {Suite: SuiteNoTests}}
	if got := NoWinnerReason(outs); got != "no admitted peer test suite: 2 vacuous, 1 no_tests" {
		t.Fatalf("NoWinnerReason = %q", got)
	}
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})())
}

func TestChooseCross_AHostileSuiteCannotStealTheWin_606(t *testing.T) {
	// H is correct but wrote a suite that fails every peer; A and B are
	// correct with honest suites. H must not win because of its suite.
	outs := []Outcome{
		{Branch: "H", ChangedLines: 1, Suite: SuiteAdmitted},
		{Branch: "A", ChangedLines: 5, Suite: SuiteAdmitted},
		{Branch: "B", ChangedLines: 5, Suite: SuiteAdmitted},
	}
	mx := m(
		[]string{CellPass, CellPass, CellPass}, // H passes everyone's suites
		[]string{CellFail, CellPass, CellPass}, // A fails H's hostile suite
		[]string{CellFail, CellPass, CellPass}, // B fails H's hostile suite
	)
	if w := ChooseCross(outs, mx); w == 0 && outs[0].Wins > outs[1].Wins {
		t.Fatalf("H won on pairwise wins it got from its own hostile suite: %+v", outs)
	}
	if !outs[0].FailsAllPeers {
		t.Fatalf("H's suite is recorded fails_all_peers: %+v", outs[0])
	}
	// Pairwise, H vs A is judged on B's suite only (both pass), and so on: all
	// tie on wins; tie 1 then prefers A and B, whose suites their peers pass.
	if w := ChooseCross(outs, mx); w == 0 {
		t.Fatalf("tie 1 must prefer an honest suite's author over H: winner %d, %+v", w, outs)
	}
}

func TestChooseCross_NoFreeRideForACandidateWithoutASuite_606(t *testing.T) {
	// F wrote no tests; A and B are correct with admitted suites; W is wrong
	// and its admitted suite agrees only with itself. F and A face the same
	// suites in their pair, so F gets no advantage from having no suite.
	outs := []Outcome{
		{Branch: "F", ChangedLines: 1, Suite: SuiteNoTests},
		{Branch: "A", ChangedLines: 5, Suite: SuiteAdmitted},
		{Branch: "B", ChangedLines: 5, Suite: SuiteAdmitted},
		{Branch: "W", ChangedLines: 5, Suite: SuiteAdmitted},
	}
	mx := m(
		[]string{CellExcluded, CellPass, CellPass, CellFail},
		[]string{CellExcluded, CellPass, CellPass, CellFail},
		[]string{CellExcluded, CellPass, CellPass, CellFail},
		[]string{CellExcluded, CellFail, CellFail, CellPass},
	)
	w := ChooseCross(outs, mx)
	if w == 0 {
		t.Fatalf("F won on a free ride: %+v", outs)
	}
	if outs[3].Wins != 0 {
		t.Fatalf("W loses every pair it is judged in: %+v", outs[3])
	}
}
