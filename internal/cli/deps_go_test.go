package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/projectdeps"
)

// `vornikctl deps install` for a Go project (GitHub #81, project dependency
// provisioning design §8.7), through the runner seam.

func goDepsFixture(t *testing.T) depsInstallInput {
	t.Helper()
	in := depsFixture(t)
	in.Entries = []projectdeps.Entry{{Ecosystem: projectdeps.EcosystemGo, Lockfile: "go.sum"}}
	for name, body := range map[string]string{"go.mod": "module m\n\ngo 1.21\n", "go.sum": "x v1.0.0 h1:abc=\n"} {
		if err := os.WriteFile(filepath.Join(in.ProjectRoot, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return in
}

// goDepsRunner is an image with Go and WITHOUT Python.
func goDepsRunner(calls *[]string) func(context.Context, string, ...string) ([]byte, error) {
	return func(_ context.Context, _ string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		*calls = append(*calls, joined)
		switch {
		case args[0] == "image":
			return []byte("sha256:aaa\n"), nil
		case strings.HasSuffix(joined, "env GOVERSION"):
			return []byte("go1.26.12\n"), nil
		case strings.HasSuffix(joined, "mod download"):
			for i, a := range args {
				if a == "-v" && strings.HasSuffix(args[i+1], ":/staging:rw,z") {
					return nil, os.MkdirAll(filepath.Join(strings.TrimSuffix(args[i+1], ":/staging:rw,z"), "mod", "cache"), 0o755)
				}
			}
		}
		return nil, errors.New("unexpected: " + joined)
	}
}

func TestDepsInstall_GoNeedsNoPython(t *testing.T) {
	in := goDepsFixture(t)
	var calls []string
	var out bytes.Buffer
	if err := runDepsInstall(context.Background(), in, goDepsRunner(&calls), &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	for _, c := range calls {
		if strings.Contains(c, in.ProjectRoot) {
			t.Errorf("a container mounts a file of the checkout, which agents can write: %s", c)
		}
	}
	store := projectdeps.NewStore(in.CacheDir)
	plan := projectdeps.NewResolver(store, "").Plan(in.ProjectRoot, in.Entries)[0]
	meta, err := store.ReadMarker(plan.Key)
	if err != nil || !plan.Materialised || meta.Interpreter != "go1.26.12" || !meta.ListsImage("vornik-agent:latest") {
		t.Fatalf("materialised=%v marker=%+v err=%v", plan.Materialised, meta, err)
	}

	calls = nil
	if err := runDepsInstall(context.Background(), in, goDepsRunner(&calls), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(calls, "\n"), "mod download") || !strings.Contains(out.String(), "already installed") {
		t.Errorf("a second run must not download again:\n%s", out.String())
	}
}

func TestDepsInstall_GoFailureLeavesNothingAndPrintsTheOfflineCommand(t *testing.T) {
	in := goDepsFixture(t)
	var calls []string
	good := goDepsRunner(&calls)
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if out, err := good(ctx, name, args...); err != nil || args[len(args)-1] != "download" {
			return out, err
		}
		return []byte("checksum mismatch"), errors.New("exit status 1")
	}
	var out bytes.Buffer
	err := runDepsInstall(context.Background(), in, run, &out)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") ||
		!strings.Contains(out.String(), "GOMODCACHE=/wheelhouse/go") || !strings.Contains(out.String(), "deps install proj --from ./wheelhouse") {
		t.Fatalf("err=%v\n%s", err, out.String())
	}
	if entries, _ := os.ReadDir(in.CacheDir); len(entries) != 0 {
		t.Errorf("a failed install left %v", entries)
	}
}

// --from for Go (design §8.11): a directory without modules is refused with the
// command that fills it, and one with modules is read without a network.
func TestDepsInstall_GoFromADirectory(t *testing.T) {
	in := goDepsFixture(t)
	in.Wheelhouse = t.TempDir()
	var calls []string
	err := runDepsInstall(context.Background(), in, goDepsRunner(&calls), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "go/cache/download") || !strings.Contains(err.Error(), "mod download") {
		t.Fatalf("want a refusal with the command that fills the directory, got %v", err)
	}
	if strings.Contains(strings.Join(calls, "\n"), "/staging") {
		t.Errorf("nothing may be installed from a directory without modules: %v", calls)
	}

	if err := os.MkdirAll(filepath.Join(in.Wheelhouse, "go", "cache", "download"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls = nil
	if err := runDepsInstall(context.Background(), in, goDepsRunner(&calls), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if fetch := calls[len(calls)-1]; !strings.Contains(fetch, "--network=none") || !strings.Contains(fetch, in.Wheelhouse+"/go/cache/download:/proxy:ro,z") {
		t.Errorf("the offline install must have no network and read the directory: %s", fetch)
	}
}
