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

// GitHub #1551: Registry.Load answers with one error for "nothing loaded" and
// for "loaded, with warnings". About 20 callers took a warning for a failed
// load. A caller that needs the difference uses LoadUsable or LoadEdited.
func TestRegistryLoad1551_CallersTellAWarningFromAFailure(t *testing.T) {
	load := regexp.MustCompile(`:?= reg\.Load\(`)
	ignored := regexp.MustCompile(`_ = reg\.Load\(`) // works with what loaded
	apart := map[string]bool{                        // reads the ValidationError itself
		"internal/service/container_registry.go": true,
		"internal/cli/support_report_local.go":   true,
	}
	files, calls := 0, 0
	for _, root := range []string{"internal", "cmd"} {
		dir := filepath.Join("..", "..", root)
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() && repowalk.SkipDir(dir, path, d.Name()) {
				return filepath.SkipDir
			}
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files++
			rel := filepath.ToSlash(strings.TrimPrefix(path, filepath.Join("..", "..")+string(filepath.Separator)))
			for i, line := range strings.Split(string(src), "\n") {
				if !load.MatchString(line) || strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				calls++
				if !ignored.MatchString(line) && !apart[rel] {
					t.Errorf("%s:%d: use LoadUsable (or LoadEdited for an edit): %s", rel, i+1, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 500 || calls < len(apart) {
		t.Fatalf("read %d files and found %d calls: the census looked in the wrong place", files, calls)
	}
}
