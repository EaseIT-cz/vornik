package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// GitHub #1537: `skill import --project` looked in <configs>/projects/projects
// and never found a project. Found at: review, observed at integration.
func TestReadProjectSwarmID_FindsTheProject_1537(t *testing.T) {
	configs := t.TempDir()
	if err := os.MkdirAll(filepath.Join(configs, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configs, "projects", "shop.yaml"), []byte("projectId: shop\ndisplayName: Shop\nswarmId: clerks\ndefaultWorkflowId: w\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readProjectSwarmID(configs, "shop"); err != nil || got != "clerks" {
		t.Errorf("got %q, %v; want clerks", got, err)
	}
	if _, err := readProjectSwarmID(configs, "shpo"); err == nil {
		t.Error("an unknown project was found")
	}
}
