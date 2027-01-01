package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1722 (audit #1697), at the level of the command: a lockfile that
// turns package builds on never reaches pip. The shapes are in
// internal/projectdeps (TestRequireHashPinned1722_*).
func TestDepsInstall1722_ALockfileThatTurnsOnABuildNeverReachesPip(t *testing.T) {
	in := depsFixture(t)
	if err := os.WriteFile(filepath.Join(in.ProjectRoot, "requirements.lock"), []byte("--no-binary :all:\n"+depsLock), 0o644); err != nil {
		t.Fatal(err)
	}
	f := goodRunner()
	var out bytes.Buffer
	err := runDepsInstall(context.Background(), in, f.run, &out)
	if err == nil || !strings.Contains(err.Error()+out.String(), "--no-binary") {
		t.Errorf("SECURITY: install answered %v, want a refusal that names the option\n%s", err, out.String())
	}
	for _, c := range f.calls {
		if strings.Contains(strings.Join(c, " "), "pip install") {
			t.Fatalf("SECURITY: pip ran on a lockfile that turns builds on: %v", c)
		}
	}
}
