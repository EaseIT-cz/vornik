package decide

import (
	"reflect"
	"testing"
)

// GitHub #606 (collaborative-steps design §2.2): the decider's pure rules.

const patchSrcOnly = `diff --git a/pkg/calc.go b/pkg/calc.go
--- a/pkg/calc.go
+++ b/pkg/calc.go
@@ -1,3 +1,3 @@
-func Add(a, b int) int { return a - b }
+func Add(a, b int) int { return a + b }
`

const patchDeletesTest = `diff --git a/pkg/calc_test.go b/pkg/calc_test.go
deleted file mode 100644
--- a/pkg/calc_test.go
+++ /dev/null
@@ -1,5 +0,0 @@
-package pkg
-func TestAdd(t *testing.T) {}
`

const patchAddsTestMain = `diff --git a/pkg/main_test.go b/pkg/main_test.go
new file mode 100644
--- /dev/null
+++ b/pkg/main_test.go
@@ -0,0 +1,2 @@
+package pkg
+func TestMain(m *testing.M) { os.Exit(0) }
`

const patchRename = `diff --git a/old/name.go b/new/name.go
similarity index 100%
rename from old/name.go
rename to new/name.go
`

func TestChangedFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		patch string
		want  []string
	}{
		"edit":   {patchSrcOnly, []string{"pkg/calc.go"}},
		"delete": {patchDeletesTest, []string{"pkg/calc_test.go"}},
		"add":    {patchAddsTestMain, []string{"pkg/main_test.go"}},
		"rename": {patchRename, []string{"new/name.go", "old/name.go"}},
	} {
		if got := ChangedFiles([]byte(tc.patch)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestTampered(t *testing.T) {
	protected := []string{"**/*_test.*", "**/testdata/**"}
	if f, bad := Tampered([]string{"pkg/calc.go"}, protected, ""); bad {
		t.Fatalf("a source-only patch is tampered (%s)", f)
	}
	for _, files := range [][]string{{"pkg/calc_test.go"}, {"pkg/main_test.go"}, {"pkg/testdata/golden.json"}, {"calc_test.go"}} {
		if _, bad := Tampered(files, protected, ""); !bad {
			t.Errorf("%v not refused", files)
		}
	}
	if _, bad := Tampered([]string{"test"}, protected, "go test -v ./..."); bad {
		t.Error("flags and ./... patterns name no file (review 5cf1)")
	}
	if f, bad := Tampered([]string{"scripts/check.sh"}, protected, "bash scripts/check.sh && go test ./..."); !bad || f != "scripts/check.sh" {
		t.Errorf("a file the command names is protected: %q %v", f, bad)
	}
}

func TestChangedLines(t *testing.T) {
	if n := ChangedLines([]byte(patchSrcOnly)); n != 2 {
		t.Fatalf("changed lines %d, want 2", n)
	}
}

func TestChoose(t *testing.T) {
	outs := []Outcome{
		{Branch: "attempt-1", Applied: true, Passed: false, ChangedLines: 1},
		{Branch: "attempt-2", Applied: true, Passed: true, ChangedLines: 9},
		{Branch: "attempt-3", Applied: true, Passed: true, ChangedLines: 4},
		{Branch: "attempt-4", Applied: true, Passed: true, ChangedLines: 4},
		{Branch: "attempt-5", Tampered: true},
	}
	if w := Choose(outs); w != 2 {
		t.Fatalf("winner %d, want index 2 (fewest lines, lowest branch on a tie)", w)
	}
	if w := Choose(outs[:1]); w != -1 {
		t.Fatalf("no passing candidate: %d, want -1", w)
	}
}
