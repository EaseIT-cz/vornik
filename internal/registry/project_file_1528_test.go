package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1528: neither the loader nor the doctor said that a file has another name.
func TestMisnamedProjectFiles_1528(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	for file, id := range map[string]string{"shop": "shop", "old": "garden"} {
		text := "projectId: " + id + "\ndisplayName: d\nswarmId: s\ndefaultWorkflowId: w\n"
		if err := os.WriteFile(filepath.Join(root, "projects", file+".yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := New()
	if err := r.Stage(root); err != nil {
		t.Fatal(err)
	}
	lines, examined := MisnamedProjectFiles(r.StagedTreeIndex())
	if examined != 2 || len(lines) != 1 || !strings.Contains(lines[0], "old.yaml") || !strings.Contains(lines[0], "garden.yaml") {
		t.Errorf("%d examined, %q", examined, lines)
	}
}
