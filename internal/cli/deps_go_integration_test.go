//go:build integration

package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/projectdeps"
	"vornik.io/vornik/internal/projectdeps/install"
)

// GitHub #81 with real podman and the real agent image (project dependency
// provisioning design §8.7): a third-party module installed by `vornikctl deps
// install` compiles, passes its test, vets and builds in a container that has
// NO network, through the mount and the variables the daemon gives an agent.
// The install itself needs proxy.golang.org. Skipped without podman or the
// agent image; a missing network fails, so the lane cannot pass by not looking.

const (
	itGoMod = "module example.com/tiny\n\ngo 1.21\n\nrequire github.com/google/uuid v1.6.0\n"
	itGoSum = "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\n" +
		"github.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=\n"
	itGoMain = "package main\n\nimport \"github.com/google/uuid\"\n\nfunc id() string { return uuid.Nil.String() }\n\nfunc main() { println(id()) }\n"
	itGoTest = "package main\n\nimport \"testing\"\n\nfunc TestID(t *testing.T) {\n\tif id() != \"00000000-0000-0000-0000-000000000000\" {\n\t\tt.Fatal(id())\n\t}\n}\n"
)

const goCommands = "go test -count=1 ./... && go vet ./... && go build -o /tmp/tiny . && /tmp/tiny"

// installAndMount runs the verb and returns the mount the daemon would make.
func installAndMount(t *testing.T, in depsInstallInput, img string) projectdeps.Mount {
	t.Helper()
	var out bytes.Buffer
	if err := runDepsInstall(context.Background(), in, execRunner, &out); err != nil {
		t.Fatalf("install: %v\n%s", err, out.String())
	}
	resolver := projectdeps.NewResolver(projectdeps.NewStore(in.CacheDir), "")
	mounts, err := resolver.Mounts("proj", resolver.Plan(in.ProjectRoot, in.Entries), img)
	if err != nil || len(mounts) != 1 {
		t.Fatalf("mounts %v %v", mounts, err)
	}
	return mounts[0]
}

// goInAgent runs script in the image as an agent has it: no network, the
// project, and the mounts with their variables.
func goInAgent(in depsInstallInput, img string, mounts []projectdeps.Mount, script string) (string, error) {
	args := []string{"run", "--rm", "--pull=never", "--network=none", "--memory=2g", "--memory-swap=2g",
		"-v", in.ProjectRoot + ":/app/workspace/project:rw,z", "--workdir", "/app/workspace/project"}
	for _, m := range mounts {
		args = append(args, "-v", m.VolumeSpec())
	}
	for k, v := range projectdeps.InjectEnv(mounts, nil) {
		args = append(args, "-e", k+"="+v)
	}
	out, err := exec.Command("podman", append(args, "--entrypoint", "sh", img, "-c", script)...).CombinedOutput()
	return string(out), err
}

func goIntegrationInput(t *testing.T, img, sum string) depsInstallInput {
	t.Helper()
	in := integrationInput(t, img, "")
	in.Entries = []projectdeps.Entry{{Ecosystem: projectdeps.EcosystemGo, Lockfile: "go.sum"}}
	in.MemoryLimit = 1 << 30
	for name, body := range map[string]string{"go.mod": itGoMod, "go.sum": sum, "main.go": itGoMain, "main_test.go": itGoTest} {
		if err := os.WriteFile(filepath.Join(in.ProjectRoot, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return in
}

func TestIntegrationDepsInstall_GoTestRunsWithoutANetwork(t *testing.T) {
	img := agentImage(t)
	in := goIntegrationInput(t, img, itGoSum)
	// A repository, as a project is: git in the container may refuse one owned
	// by another uid, and go build must not depend on it.
	if out, err := exec.Command("git", "init", "-q", in.ProjectRoot).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	mount := installAndMount(t, in, img)
	out, err := goInAgent(in, img, []projectdeps.Mount{mount}, goCommands)
	if err != nil || !strings.Contains(out, "ok  \texample.com/tiny") || !strings.Contains(out, "00000000-0000") {
		t.Fatalf("go must work offline with the mounted modules: %v\n%s", err, out)
	}
	// Without the mount the same commands fail, so the mount is what worked.
	if out, err := goInAgent(in, img, nil, goCommands); err == nil {
		t.Fatalf("the control run without the mount passed:\n%s", out)
	}
	// The mount is read-only.
	if out, _ := goInAgent(in, img, []projectdeps.Mount{mount}, `touch "$(go env GOMODCACHE)/x"`); !strings.Contains(out, "/app/deps/go/mod/x': Read-only file system") {
		t.Fatalf("the module cache must be mounted read-only, got:\n%s", out)
	}

	// Go makes module directories read-only by default; the installed tree can
	// still be removed, and installed again.
	if err := os.RemoveAll(mount.HostPath); err != nil {
		t.Fatalf("remove the installed tree: %v", err)
	}
	installAndMount(t, in, img)
}

func TestIntegrationDepsInstall_GoWrongHashIsRefused(t *testing.T) {
	img := agentImage(t)
	in := goIntegrationInput(t, img, strings.Replace(itGoSum, "h1:NIva", "h1:XIva", 1))
	var out bytes.Buffer
	err := runDepsInstall(context.Background(), in, execRunner, &out)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("a module that differs from go.sum must be refused by its checksum, got %v\n%s", err, out.String())
	}
	entries, _ := os.ReadDir(in.CacheDir)
	for _, e := range entries {
		t.Errorf("a refused install must leave nothing in the cache, found %s", e.Name())
	}
}

// Design §8.11: the printed command, pasted into a shell on a connected host,
// fills a directory; an install from it with no network gives a tree that the
// agent's go works with. A module go.sum does not list cannot be checked
// offline and is refused.
func TestIntegrationDepsInstall_GoFromADirectoryWithoutANetwork(t *testing.T) {
	img := agentImage(t)
	in := goIntegrationInput(t, img, itGoSum)
	dir := t.TempDir()
	fill := exec.Command("sh", "-c", install.GoOfflineCommand(img, filepath.Join(in.ProjectRoot, "go.sum")))
	fill.Dir = dir
	if out, err := fill.CombinedOutput(); err != nil {
		t.Fatalf("the printed command: %v\n%s", err, out)
	}
	in.Wheelhouse = filepath.Join(dir, "wheelhouse")

	mount := installAndMount(t, in, img)
	if out, err := goInAgent(in, img, []projectdeps.Mount{mount}, goCommands); err != nil || !strings.Contains(out, "ok  \texample.com/tiny") {
		t.Fatalf("go must work with modules installed from the directory: %v\n%s", err, out)
	}

	_, onlyGoMod, _ := strings.Cut(itGoSum, "\n")
	for name, sum := range map[string]string{
		"go mod tidy":       onlyGoMod,
		"checksum mismatch": strings.Replace(itGoSum, "h1:NIva", "h1:XIva", 1),
	} {
		bad := goIntegrationInput(t, img, sum)
		bad.Wheelhouse = in.Wheelhouse
		if err := runDepsInstall(context.Background(), bad, execRunner, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("want a refusal naming %q, got %v", name, err)
		}
	}
}
