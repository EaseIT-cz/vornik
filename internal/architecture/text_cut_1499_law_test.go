package architecture

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// textCut is a text that is cut at a byte and marked as cut.
var textCut = regexp.MustCompile(`\[:[^\[\]:]+\]\s*\+\s*"(…|\.\.\.)`)

// textCutExempt holds the files whose own cut is right.
var textCutExempt = map[string]string{
	"internal/chatview/chatview.go":                "moves the cut back to the start of a character itself",
	"internal/memory/memory_list.go":               "moves the cut back to the start of a character itself",
	"internal/service/agentadmin_preview_calls.go": "moves the cut back to the start of a character itself",
	"internal/forge/github/check_run_801.go":       "moves the cut back to the start of a character itself",
	"internal/telegram/richtext.go":                "moves the cut back to the start of a character itself",
	"internal/ui/insights_adoption.go":             "cuts an id that Vornik made, which is ASCII",
}

// GitHub #1499 (found at review): a text that is cut at a byte can end inside a
// character. The page or the terminal then shows a wrong sign, and PostgreSQL
// refuses the whole row. textutil.TruncateBytes cuts before the character.
//
// What it cannot see: a cut that adds no mark, or adds it on another line.
func TestLaw1499_TextIsNotCutInsideACharacter(t *testing.T) {
	root := moduleRoot(t)
	files, seen := 0, map[string]bool{}
	for _, top := range []string{"internal", "cmd"} {
		walkRoot := filepath.Join(root, top)
		err := filepath.WalkDir(walkRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if repowalk.SkipDir(walkRoot, path, d.Name(), "testdata") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			files++
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			for i, line := range strings.Split(string(src), "\n") {
				if !textCut.MatchString(line) {
					continue
				}
				if textCutExempt[filepath.ToSlash(rel)] != "" {
					seen[filepath.ToSlash(rel)] = true
					continue
				}
				t.Errorf("%s:%d cuts a text at a byte: use textutil.TruncateBytes: %s", rel, i+1, strings.TrimSpace(line))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	requireExamined(t, "text cut law", "Go files", files, 500)
	for f := range textCutExempt {
		if _, err := os.Stat(filepath.Join(root, f)); err == nil && !seen[f] {
			t.Errorf("%s cuts no text any more: remove its exemption", f)
		}
	}
}
