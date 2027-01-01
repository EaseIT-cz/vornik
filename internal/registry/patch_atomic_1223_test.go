package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/configlock"
)

// GitHub #1223 (found at review): the patches read a project file, changed it
// and wrote it back without the config-write lock, so a console save made in
// between was lost, and truncated the file, so a reload in between read half
// of it.
func TestProjectPatches1223_KeepAConcurrentEditAndReplaceTheFile(t *testing.T) {
	for name, patch := range map[string]func(dir string) error{
		"autonomy": func(dir string) error { return patchProjectAutonomyEnabled(dir, "p1", true) },
		"mcp subscription": func(dir string) error {
			_, err := SubscribeProjectToMCPServer(dir, "p1", "scraper", []string{"fetch"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "projects", "p1.yaml")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			const before = "projectId: p1\ndisplayName: old\nautonomy:\n  enabled: false\n"
			if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
			open, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = open.Close() }()
			// A console save starts between the patch's read and its write.
			saved := make(chan struct{})
			afterPatchRead = func() {
				go func() {
					defer close(saved)
					defer configlock.Lock()()
					b, _ := os.ReadFile(path)
					_ = os.WriteFile(path, []byte(strings.Replace(string(b), "displayName: old", "displayName: new", 1)), 0o600)
				}()
				select { // without the lock the save lands here, and is lost
				case <-saved:
				case <-time.After(100 * time.Millisecond):
				}
			}
			defer func() { afterPatchRead = func() {} }()
			if err := patch(dir); err != nil {
				t.Fatal(err)
			}
			held := make([]byte, 512)
			if n, _ := open.Read(held); string(held[:n]) != before {
				t.Errorf("a reader that had the file open got %q", held[:n])
			}
			<-saved
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(got), "displayName: new") {
				t.Errorf("the concurrent edit was lost:\n%s", got)
			}
			if !strings.Contains(string(got), "enabled: true") && !strings.Contains(string(got), "scraper") {
				t.Errorf("the patch was lost:\n%s", got)
			}
		})
	}
}
