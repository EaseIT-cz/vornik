package registry

// PageDrop is one host's own publishing service (pagedrop-publishing-design,
// Amendment 2026-11-28), but the product shipped workflows and a swarm role
// that call its tools: on a new install deep-research, a candidate of the
// seeded assistant, wrote its report and then ended FAILED on every run.
// No shipped config may name it.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

func TestShippedConfigs_NamePageDropNowhere(t *testing.T) {
	root := filepath.Join("..", "..", "configs")
	examined := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if repowalk.SkipDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		examined++
		text := string(raw)
		if strings.Contains(strings.ToLower(text), "pagedrop") {
			t.Errorf("%s names PageDrop, a host-local service no new install has", path)
		}
		// The word alone misses a publish tail (review 56a4 F2): no shipped
		// role publishes, and no gate waits on a publish result.
		if strings.Contains(text, `role: "publisher"`) || strings.Contains(text, `- name: "publisher"`) {
			t.Errorf("%s has a publisher role, whose only tools were PageDrop's", path)
		}
		if strings.Contains(text, "published.ok") {
			t.Errorf("%s gates on published.ok, a publish result", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if examined < 50 {
		t.Fatalf("examined %d files under %s; the walk is not reading the shipped tree", examined, root)
	}
}
