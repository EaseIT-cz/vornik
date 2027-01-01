package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/projectdeps"
)

// Go modules (GitHub #81, project dependency provisioning design §8.7).

func TestGoFetcher_Argv(t *testing.T) {
	f := &fakeRunner{}
	if err := GoFetcher(f.run, "vornik-agent:latest", "/srv/ws/proj/go.sum", "", limit428)(context.Background(), "/cache/.staging-1"); err != nil {
		t.Fatal(err)
	}
	// The whole argv: each variable is a security decision, and an extra
	// mount or a missing setting must not pass unseen.
	want := []string{
		"run", "--rm", "--pull=never", "--userns=keep-id", "--memory=1073741824", "--memory-swap=1073741824",
		"-v", "/srv/ws/proj/go.mod:/lock/go.mod:ro,z",
		"-v", "/srv/ws/proj/go.sum:/lock/go.sum:ro,z",
		"-v", "/cache/.staging-1:/staging:rw,z",
		"--workdir", "/lock",
		"-e", "GOENV=off",
		"-e", "GOPROXY=https://proxy.golang.org",
		"-e", "GOVCS=*:off",
		"-e", "GOSUMDB=sum.golang.org",
		"-e", "GOPRIVATE=", "-e", "GONOPROXY=", "-e", "GONOSUMDB=", "-e", "GOINSECURE=",
		"-e", "GOTOOLCHAIN=local",
		"-e", "GOWORK=off",
		"-e", "GOAUTH=off",
		"-e", "GOFLAGS=-modcacherw",
		"-e", "GOMODCACHE=/staging/mod",
		"--entrypoint", "go", "--", "vornik-agent:latest", "mod", "download",
	}
	if !slices.Equal(f.calls[0].args, want) {
		t.Errorf("argv:\n%v\nwant:\n%v", f.calls[0].args, want)
	}
}

// Offline (design §8.11): no network, the modules read-only, and every other
// setting as in a connected install, the checksum database included.
func TestGoFetcher_OfflineArgv(t *testing.T) {
	connected, offline := &fakeRunner{}, &fakeRunner{}
	if err := GoFetcher(connected.run, "img", "/p/go.sum", "", 0)(context.Background(), "/cache/s"); err != nil {
		t.Fatal(err)
	}
	if err := GoFetcher(offline.run, "img", "/p/go.sum", "/mnt/usb", 0)(context.Background(), "/cache/s"); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(connected.calls[0].args)
	want[slices.Index(want, "GOPROXY=https://proxy.golang.org")] = "GOPROXY=file:///proxy"
	at := slices.Index(want, "-v")
	want = slices.Insert(want, at, "--network=none", "-v", "/mnt/usb/go/cache/download:/proxy:ro,z")
	if !slices.Equal(offline.calls[0].args, want) {
		t.Errorf("argv:\n%v\nwant:\n%v", offline.calls[0].args, want)
	}
	unlisted := func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`verifying module: Get "https://sum.golang.org/lookup/x@v1.0.0": dial tcp`), exitErr(1)
	}
	if err := GoFetcher(unlisted, "img", "/p/go.sum", "/mnt/usb", 0)(context.Background(), "/cache/s"); err == nil || !strings.Contains(err.Error(), "go mod tidy") {
		t.Errorf("a module go.sum does not list needs its remedy, not a dial error alone: %v", err)
	}
	f := &fakeRunner{}
	if err := GoFetcher(f.run, "img", "/p/go.sum", "/mnt:x", 0)(context.Background(), "/cache/s"); err == nil || len(f.calls) != 0 {
		t.Errorf("a bad offline directory must be refused before anything runs: %v", err)
	}
}

// The command is pasted into a shell on another host, and its paths and image
// are configuration.
func TestGoOfflineCommand(t *testing.T) {
	cmd := GoOfflineCommand("img:1", "/p/a'b; id/go.sum")
	for _, want := range []string{
		"mkdir -p wheelhouse && podman run",
		`'/p/a'"'"'b; id/go.mod:/lock/go.mod:ro,z'`,
		`'/p/a'"'"'b; id/go.sum:/lock/go.sum:ro,z'`,
		`"$PWD/wheelhouse":/wheelhouse:rw,z`,
		"'GOPROXY=https://proxy.golang.org'", "'GOVCS=*:off'", "'GOMODCACHE=/wheelhouse/go'",
		"--entrypoint go -- 'img:1' mod download",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("missing %s in:\n%s", want, cmd)
		}
	}
}

func TestGoFetcher_Refusals(t *testing.T) {
	f := &fakeRunner{}
	if err := GoFetcher(f.run, "--privileged", "/p/go.sum", "", 0)(context.Background(), "/cache/s"); err == nil || len(f.calls) != 0 {
		t.Errorf("a bad image reference must be refused before anything runs: %v", err)
	}
	if err := GoFetcher(f.run, "img", "/p:x/go.sum", "", 0)(context.Background(), "/cache/s"); err == nil || len(f.calls) != 0 {
		t.Errorf("a bad mount source must be refused before anything runs: %v", err)
	}
	fail := func(code int) Runner {
		return func(context.Context, string, ...string) ([]byte, error) {
			return []byte("SECURITY ERROR"), exitErr(code)
		}
	}
	err := GoFetcher(fail(1), "img", "/p/go.sum", "", limit428)(context.Background(), "/cache/s")
	if err == nil || !strings.Contains(err.Error(), "SECURITY ERROR") || strings.Contains(err.Error(), "memory limit") {
		t.Errorf("go's own diagnostic must reach the operator: %v", err)
	}
	err = GoFetcher(fail(137), "img", "/p/go.sum", "", limit428)(context.Background(), "/cache/s")
	if err == nil || !strings.Contains(err.Error(), "go mod download in img was killed (exit 137)") || !strings.Contains(err.Error(), "1.0 GiB") {
		t.Errorf("a download killed at the limit must say so: %v", err)
	}
}

// The module cache is source, so the images need not agree on a version; the
// first one that has Go does the download.
func TestChooseGo(t *testing.T) {
	run := func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if !has(args, "--pull=never") || !has(args, "--network=none") || !has(args, "--memory=1073741824") {
			t.Errorf("probe argv: %v", args)
		}
		if has(args, "with-go:1") {
			return []byte("go1.26.12\n"), nil
		}
		return []byte("go: not found"), errors.New("exit 127")
	}
	img, version, err := ChooseGo(context.Background(), run, []string{"a:1", "with-go:1"}, limit428)
	if err != nil || img != "with-go:1" || version != "go1.26.12" {
		t.Errorf("got %q %q %v", img, version, err)
	}
	if _, _, err := ChooseGo(context.Background(), run, []string{"a:1"}, limit428); err == nil || !strings.Contains(err.Error(), "a:1") {
		t.Errorf("no image with Go: want a refusal naming the images, got %v", err)
	}
}

// The containers mount private copies of the bytes the key was computed over.
// An agent that swaps the checkout's file for a link after the plan changes
// nothing (design §8.7.2 item 9).
func TestWriteLockfiles_UsesThePlannedBytesNotTheCheckout(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{"go.mod": "module m\n", "go.sum": "planned\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan := projectdeps.NewResolver(projectdeps.NewStore(t.TempDir()), "").Plan(root, []projectdeps.Entry{{Ecosystem: projectdeps.EcosystemGo, Lockfile: "go.sum"}})[0]
	if plan.Problem != nil {
		t.Fatal(plan.Problem)
	}
	for _, name := range []string{"go.mod", "go.sum"} {
		if err := os.Remove(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/etc/passwd", filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	lock, cleanup, err := WriteLockfiles(plan)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(lock, root) {
		t.Errorf("%s is in the checkout", lock)
	}
	for path, want := range map[string]string{lock: "planned\n", filepath.Join(filepath.Dir(lock), "go.mod"): "module m\n"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s = %q %v, want %q", path, got, err, want)
		}
	}
	cleanup()
	if _, err := os.Stat(filepath.Dir(lock)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cleanup left the copies: %v", err)
	}
}
