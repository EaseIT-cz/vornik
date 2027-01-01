package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/configlock"
)

// GitHub #1425 (found at review): the doctor's spelling repair wrote the
// project file without asking whether this daemon is the config writer.
func TestConfigWriterFence1425_DoctorSpellingRepairRefuses(t *testing.T) {
	configlock.SetWriterCheck(func(context.Context) (bool, string) { return false, "lease held by node-b" })
	t.Cleanup(func() { configlock.SetWriterCheck(nil) })
	dir := t.TempDir()
	path := filepath.Join(dir, "p1.yaml")
	const body = "projectId: p1\ndisplay_name: P\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, items, healed, _ := (&DoctorHandlers{}).scanProjectFiles(dir, entries, true)
	if got, _ := os.ReadFile(path); string(got) != body {
		t.Fatalf("a refused repair changed the file:\n%s", got)
	}
	if len(healed) != 0 || !strings.Contains(strings.Join(items, "\n"), "not the config writer") {
		t.Fatalf("healed = %v, items = %v; want the refusal named", healed, items)
	}
}
