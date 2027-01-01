package projectdeps

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Go modules (GitHub #81, project dependency provisioning design §8.7).

const (
	testGoMod = "module example.com/tiny\n\ngo 1.21\n\nrequire github.com/google/uuid v1.6.0\n"
	testGoSum = "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\n"
)

func TestManifestValidate_GoNamesItsGoSum(t *testing.T) {
	for _, lock := range []string{"go.sum", "backend/go.sum"} {
		if err := (Manifest{Entries: []Entry{{Ecosystem: EcosystemGo, Lockfile: lock}}}).Validate(); err != nil {
			t.Errorf("%s: %v", lock, err)
		}
	}
	for _, lock := range []string{"go.mod", "deps.lock"} {
		err := (Manifest{Entries: []Entry{{Ecosystem: EcosystemGo, Lockfile: lock}}}).Validate()
		if err == nil || !strings.Contains(err.Error(), "go.sum") {
			t.Errorf("%s: want a refusal naming go.sum, got %v", lock, err)
		}
	}
}

func goPlan(t *testing.T, mod, sum string) Plan {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{"go.mod": mod, "go.sum": sum} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := NewResolver(NewStore(t.TempDir()), "").Plan(root, []Entry{{Ecosystem: EcosystemGo, Lockfile: "go.sum"}})[0]
	if p.Problem != nil {
		t.Fatalf("plan: %v", p.Problem)
	}
	return p
}

// go.mod selects the versions and go.sum pins their content: a change of
// either is another tree.
func TestPlan_GoKeyCoversBothFiles(t *testing.T) {
	base := goPlan(t, testGoMod, testGoSum)
	if !strings.HasPrefix(base.Key, "go-") {
		t.Errorf("key = %q", base.Key)
	}
	if again := goPlan(t, testGoMod, testGoSum); again.Key != base.Key {
		t.Errorf("the same files gave two keys: %s and %s", base.Key, again.Key)
	}
	for name, other := range map[string]Plan{
		"go.mod changed":           goPlan(t, testGoMod+"\n", testGoSum),
		"go.sum changed":           goPlan(t, testGoMod, testGoSum+"\n"),
		"bytes moved between them": goPlan(t, testGoMod+testGoSum[:10], testGoSum[10:]),
	} {
		if other.Key == base.Key {
			t.Errorf("%s: the key did not change", name)
		}
	}
}

func TestPlan_GoWithoutGoModIsAProblem(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.sum"), []byte(testGoSum), 0o644); err != nil {
		t.Fatal(err)
	}
	p := NewResolver(NewStore(t.TempDir()), "").Plan(root, []Entry{{Ecosystem: EcosystemGo, Lockfile: "go.sum"}})[0]
	if p.Problem == nil || !strings.Contains(p.Problem.Error(), "go.mod") {
		t.Fatalf("want a problem naming go.mod, got %v", p.Problem)
	}
}

func TestInjectEnv_Go(t *testing.T) {
	mounts := []Mount{{Ecosystem: EcosystemGo, HostPath: "/host/go-abc"}}
	env := InjectEnv(mounts, map[string]string{"PATH": "/usr/bin"})
	want := map[string]string{"GOMODCACHE": "/app/deps/go/mod", "GOPROXY": "off", "GOFLAGS": "-mod=readonly -buildvcs=false", "GOTOOLCHAIN": "local"}
	if len(env) != len(want) {
		t.Errorf("env = %v, want exactly %v (no GOCACHE: it must stay writable; no PATH)", env, want)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}

	// A role's own value wins, except for the directory the tree is mounted at.
	role := map[string]string{"GOFLAGS": "-count=1", "GOPROXY": "https://proxy.example", "GOTOOLCHAIN": "auto", "GOMODCACHE": "/elsewhere"}
	env = InjectEnv(mounts, role)
	if len(env) != 1 || env["GOMODCACHE"] != "/app/deps/go/mod" {
		t.Errorf("env = %v, want only GOMODCACHE injected over the role's values", env)
	}
}

// Agents can write the checkout, and the daemon plans over it: a link out of
// the project, or a file that never ends, must not be read (design
// §8.7.2 item 9). Both ecosystems, and go.mod as well as the declared file.
func TestPlan_RefusesLinksOutOfTheProjectAndIrregularFiles(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte(testGoMod), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		eco    Ecosystem
		lock   string
		link   string
		target string
		want   string
	}{
		{"go.sum outside", EcosystemGo, "go.sum", "go.sum", outside, "escapes"},
		{"go.mod outside", EcosystemGo, "go.sum", "go.mod", outside, "escapes"},
		{"pip lockfile outside", EcosystemPip, "r.lock", "r.lock", "/dev/zero", "escapes"},
		{"a directory", EcosystemPip, "r.lock", "r.lock", ".", "not a regular file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for _, name := range []string{"go.mod", "go.sum"} {
				if name != tt.link {
					if err := os.WriteFile(filepath.Join(root, name), []byte(testGoSum), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := os.Symlink(tt.target, filepath.Join(root, tt.link)); err != nil {
				t.Fatal(err)
			}
			p := NewResolver(NewStore(t.TempDir()), "").Plan(root, []Entry{{Ecosystem: tt.eco, Lockfile: tt.lock}})[0]
			if p.Problem == nil || !strings.Contains(p.Problem.Error(), tt.want) {
				t.Fatalf("want a problem saying %q, got %v", tt.want, p.Problem)
			}
		})
	}
	// A link inside the project is fine.
	root := t.TempDir()
	for _, name := range []string{"real.sum", "go.mod"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(testGoSum), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("real.sum", filepath.Join(root, "go.sum")); err != nil {
		t.Fatal(err)
	}
	if p := NewResolver(NewStore(t.TempDir()), "").Plan(root, []Entry{{Ecosystem: EcosystemGo, Lockfile: "go.sum"}})[0]; p.Problem != nil {
		t.Fatalf("a link inside the project: %v", p.Problem)
	}
}
