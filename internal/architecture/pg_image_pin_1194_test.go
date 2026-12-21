package architecture

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// GitHub #1194 (postgres image pin design §2.6): every place that runs the
// bundled Postgres names the image by one digest. A floating tag lets a pull
// or a rescheduled pod put a newer glibc on an existing volume, which needs a
// collation rebuild nothing would have run. Found at: production (2026-12-20,
// #1101). Lower because: the hazard is a deployment file naming a tag; this
// reads every such file.
func TestBundledPostgresImageIsOneDigest_1194(t *testing.T) {
	root := filepath.Join("..", "..")
	files := []string{
		"deployments/podman/deps.compose.yaml",
		"deployments/podman/cluster.compose.yaml",
		".github/workflows/ci.yaml",
	}
	// The Enterprise tree also carries the Community publish workflow and the
	// public CI template; the exported Community tree has neither (nor the
	// export script). Found at: e2e-lane (the CE export gate, CI run
	// 50808687350, 2026-12-21: the test failed reading a file the export
	// drops). The floor below is per tree, so a moved file still fails.
	community := false
	if _, err := os.Stat(filepath.Join(root, "scripts/export-public-ce.sh")); err != nil {
		community = true
	} else {
		files = append(files, ".github/workflows/publish-ce.yaml", "scripts/public-ce-templates/ci.yaml")
	}
	ref := regexp.MustCompile(`pgvector/pgvector([:@][A-Za-z0-9:._-]+)`)
	digests := map[string]bool{}
	examined := 0
	for _, f := range files {
		raw, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") || !strings.Contains(trimmed, "image:") {
				continue
			}
			for _, m := range ref.FindAllStringSubmatch(trimmed, -1) {
				examined++
				if !strings.HasPrefix(m[1], "@sha256:") {
					t.Errorf("%s:%d names the Postgres image by tag (%s): pin it by digest", f, i+1, m[0])
					continue
				}
				digests[m[1]] = true
			}
		}
	}
	values, err := os.ReadFile(filepath.Join(root, "deployments/helm/vornik/values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`(?m)^\s+digest:\s*(sha256:[0-9a-f]{64})`).FindStringSubmatch(string(values)); m == nil {
		t.Error("the Helm chart's postgres.image.digest is not set")
	} else {
		examined++
		digests["@"+m[1]] = true
	}
	floor := 6
	if community {
		floor = 4
	}
	if examined < floor {
		t.Fatalf("examined %d image references, want at least %d: a file moved and the test stopped seeing it", examined, floor)
	}
	if len(digests) != 1 {
		t.Errorf("the bundled Postgres is pinned to %d different digests %v, want one", len(digests), digests)
	}
}
