package decide

import (
	"strings"
	"testing"
)

// GitHub #1108 (added, 2026.12.3 audit g3-6): the patch parser's scanner
// stopped silently at a line over 4 MiB, so every file after that line was
// missing from ChangedFiles, and Tampered never saw a protected test file
// listed after it. The scanner now takes a line as long as the whole patch.
func TestPatchParser_ReadsPastAVeryLongLine_1108(t *testing.T) {
	long := "+" + strings.Repeat("x", 5<<20)
	patch := "diff --git a/big.txt b/big.txt\n--- a/big.txt\n+++ b/big.txt\n@@ -1 +1 @@\n-old\n" + long + "\n" +
		"diff --git a/pkg/a_test.go b/pkg/a_test.go\n--- a/pkg/a_test.go\n+++ b/pkg/a_test.go\n@@ -1 +1 @@\n-x\n+y\n"
	files := ChangedFiles([]byte(patch))
	if strings.Join(files, ",") != "big.txt,pkg/a_test.go" {
		t.Fatalf("changed files %v, want both", files)
	}
	if f, bad := Tampered(files, []string{"**/*_test.go"}, ""); !bad || f != "pkg/a_test.go" {
		t.Fatalf("the protected test file after the long line was not seen: %q %v", f, bad)
	}
	if n := ChangedLines([]byte(patch)); n != 4 {
		t.Fatalf("changed lines %d, want 4", n)
	}
}
