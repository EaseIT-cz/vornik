package podman

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1571: the six compose files were one podman-compose project, named
// after this folder. "down -v" of a trial cluster deleted a volume of the
// trading stack, and would have deleted a database whose container was removed.
func TestCompose1571_TheClusterSharesItsProjectWithNoOtherStack(t *testing.T) {
	files, err := filepath.Glob("*.compose.yaml")
	if err != nil || len(files) < 2 {
		t.Fatalf("found %v, err %v", files, err)
	}
	projects := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var c struct{ Name string }
		if err := yaml.Unmarshal(data, &c); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if c.Name == "" {
			c.Name = "podman" // the folder's name
		}
		projects[f] = c.Name
	}
	cluster := projects["cluster.compose.yaml"]
	for f, p := range projects {
		if f != "cluster.compose.yaml" && p == cluster {
			t.Errorf("cluster.compose.yaml and %s are both project %q: down -v of one deletes the volumes of the other", f, p)
		}
	}
}

// The installer and the guide told people to add -v to a stack that shares its
// project.
func TestCompose1571_NobodyIsToldToUseDownV(t *testing.T) {
	for _, f := range []string{"README.md", "quickstart.sh"} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "add -v") && !strings.Contains(line, "never") ||
				strings.Contains(line, "compose.yaml down -v") && !strings.Contains(line, "cluster.compose.yaml") {
				t.Errorf("%s:%d recommends down -v: %s", f, i+1, line)
			}
		}
	}
}
