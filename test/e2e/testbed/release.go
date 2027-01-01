//go:build e2e_http || e2e_ui

package testbed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/testutil/testenv"
	"vornik.io/vornik/test/e2e/hermes"
)

// Release is one version of Vornik as an installation has it on disk.
type Release struct {
	Name   string
	Daemon string   // the daemon program
	Ctl    string   // vornikctl
	Tree   string   // the source tree of that version: configuration and agent program
	Env    []string // variables its daemon needs
}

const communityRepo = "https://github.com/EaseIT-cz/vornik"

// Published is a released Community version: the two programs from the
// release page, checked against its checksums.txt, and the tag's source. They
// are kept in VORNIK_E2E_RELEASES (else the user's cache folder), and the
// programs are checked again each time.
func Published(t testing.TB, version string) Release {
	t.Helper()
	root := os.Getenv("VORNIK_E2E_RELEASES")
	if root == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		root = filepath.Join(cache, "vornik-e2e-releases")
	}
	dir := filepath.Join(root, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	assets := communityRepo + "/releases/download/" + version + "/"
	fetch(t, assets+"checksums.txt", filepath.Join(dir, "checksums.txt"))
	sums, err := os.ReadFile(filepath.Join(dir, "checksums.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"vornik-linux-amd64", "vornikctl-linux-amd64"} {
		p := filepath.Join(dir, name)
		fetch(t, assets+name, p)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		if !strings.Contains(string(sums), hex.EncodeToString(sum[:])+"  "+name+"\n") {
			t.Fatalf("%s is not the file checksums.txt names; remove it and run again", p)
		}
		if err := os.Chmod(p, 0o755); err != nil { //nolint:gosec // a program has to be executable
			t.Fatal(err)
		}
	}
	tree := filepath.Join(dir, "src")
	if _, err := os.Stat(tree); err != nil {
		fetch(t, communityRepo+"/archive/refs/tags/"+version+".tar.gz", filepath.Join(dir, "src.tgz"))
		tmp := tree + ".part"
		_ = os.RemoveAll(tmp)
		if err := os.MkdirAll(tmp, 0o755); err != nil {
			t.Fatal(err)
		}
		run(t, dir, "tar", "xzf", "src.tgz", "-C", tmp, "--strip-components=1")
		if err := os.Rename(tmp, tree); err != nil {
			t.Fatal(err)
		}
	}
	return Release{Name: version, Daemon: filepath.Join(dir, "vornik-linux-amd64"),
		Ctl: filepath.Join(dir, "vornikctl-linux-amd64"), Tree: tree}
}

// fetch downloads url to path once.
func fetch(t testing.TB, url, path string) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		return
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	f, err := os.Create(path + ".part")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".part", path); err != nil {
		t.Fatal(err)
	}
}

func run(t testing.TB, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, testenv.Clean()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

// ThisTree is the version under test, built from this tree.
func ThisTree(t testing.TB, ee bool) Release {
	t.Helper()
	bin, err := build(ee)
	if err != nil {
		t.Fatal(err)
	}
	return Release{Name: "this tree", Daemon: bin.daemon, Ctl: buildCtl(t, repoRoot(), ee), Tree: repoRoot(), Env: bin.env}
}

// Tree is a version built from the checkout at dir, for the Enterprise
// edition, whose releases are not public. The checkout is the caller's.
func Tree(t testing.TB, name, dir string, ee bool) Release {
	t.Helper()
	pkg := "vornik"
	if ee {
		pkg = "vornik-enterprise"
	}
	out := filepath.Join(t.TempDir(), pkg)
	run(t, dir, "go", "build", "-ldflags", editionFlag(ee), "-o", out, "./cmd/"+pkg)
	r := Release{Name: name, Daemon: out, Ctl: buildCtl(t, dir, ee), Tree: dir}
	if ee {
		hash := exec.Command(out, "--eula-version")
		hash.Env = testenv.Clean()
		b, err := hash.CombinedOutput()
		_, rest, ok := strings.Cut(string(b), "sha256 ")
		if err != nil || !ok {
			t.Fatalf("%s --eula-version failed: %v %s", name, err, b)
		}
		r.Env = []string{"VORNIK_EULA_ACCEPTED_HASH=" + strings.TrimRight(strings.Fields(rest)[0], ")")}
	}
	return r
}

func editionFlag(ee bool) string {
	edition := "community"
	if ee {
		edition = "enterprise"
	}
	return "-X main.Edition=" + edition
}

func buildCtl(t testing.TB, tree string, ee bool) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "vornikctl")
	run(t, tree, "go", "build", "-ldflags", editionFlag(ee), "-o", out, "./cmd/vornikctl")
	return out
}

// StartRelease is Start with the programs, the shipped configuration and the
// agent program of r. It lays them out as an installation: Dir/bin holds the
// programs, and Upgrade replaces them there.
func StartRelease(t testing.TB, r Release, o Options) *World {
	t.Helper()
	w := Install(t, r, o)
	if err := w.start(); err != nil {
		t.Fatal(err)
	}
	return w
}

// Install is StartRelease up to the first start: programs and configuration
// are there, and no daemon has run. StartAgain starts it.
func Install(t testing.TB, r Release, o Options) *World {
	t.Helper()
	bin, err := build(false) // the stand-in Podman is this tree's for every release
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "vornik-testbed-*")
	if err != nil {
		t.Fatal(err)
	}
	w := &World{Dir: dir, Configs: filepath.Join(dir, "configs"), Database: filepath.Join(dir, "vornik.db"),
		AdminKey: "sk-vornik-e2e-administrator-0123456789", opts: o,
		binaries: &binaries{daemon: filepath.Join(dir, "bin", "vornik"), tools: filepath.Join(dir, "bin", "tools"),
			podman: bin.podman, env: r.Env}}
	w.Model = &hermes.LLMStub{Final: Answer("Done."), Usage: hermes.StubUsage{Prompt: 1200, Completion: 300}, EmbeddingDim: 1024}
	w.Model.SetScripts(append(append([]Script(nil), o.Scripts...), exampleScripts()...)...)
	w.model = httptest.NewServer(w.Model)
	t.Cleanup(func() { w.Close(t.Failed()) })
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	w.URL = fmt.Sprintf("http://127.0.0.1:%d", port)
	if err := w.layOut(port); err != nil { // the files an operator writes, and this tree's shipped ones
		t.Fatal(err)
	}
	w.shipped(t, r, true)
	return w
}

// Upgrade replaces the stopped daemon's version as the updater does
// (deployments/podman/vornik-update.sh): the programs, then the shipped
// configuration through that version's config-deploy.sh. It starts nothing.
func (w *World) Upgrade(t testing.TB, r Release) {
	t.Helper()
	if w.cmd != nil {
		t.Fatal("testbed: stop the daemon before the upgrade")
	}
	w.binaries.env = r.Env
	w.shipped(t, r, false)
}

// TryStart starts the daemon and returns why it did not come up, for a test
// of a start that has to be refused.
func (w *World) TryStart() error {
	err := w.start()
	if err != nil {
		w.Kill()
	}
	return err
}

// shipped puts a release's own files into the installation. fresh removes
// the shipped files of another version first.
func (w *World) shipped(t testing.TB, r Release, fresh bool) {
	t.Helper()
	for from, to := range map[string]string{r.Daemon: w.binaries.daemon, r.Ctl: w.ctl()} {
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(to) // a running program cannot be written to
		if err := copyProgram(from, to); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []struct{ name, pkg string }{{"vornik-agent-helper", "./cmd/agent-helper"}, {"mcp-bridge", "./cmd/mcp-bridge"}} {
		run(t, r.Tree, "go", "build", "-o", filepath.Join(w.binaries.tools, tool.name), tool.pkg)
	}
	if fresh {
		if err := os.RemoveAll(w.Configs); err != nil {
			t.Fatal(err)
		}
	}
	w.deploy(t, r)
	if fresh {
		pricing := filepath.Join(w.Configs, "pricing.yaml")
		b, err := os.ReadFile(pricing)
		if err != nil {
			t.Fatal(err)
		}
		own := w.ownFiles()
		own["pricing.yaml"] = strings.Replace(string(b), "\nmodels:\n", "\nmodels:\n  "+ModelName+": { input: 2.00, output: 6.00 }\n", 1)
		for name, body := range own {
			p := filepath.Join(w.Configs, name)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	settings := fmt.Sprintf(`{"entrypoint": %q, "tools": %q}`,
		filepath.Join(r.Tree, "images", "vornik-agent", "entrypoint.sh"), w.binaries.tools)
	if err := os.WriteFile(filepath.Join(w.Dir, "path", "stand-in.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (w *World) ownFiles() map[string]string {
	files := map[string]string{}
	if !w.opts.Empty {
		for name, body := range exampleFiles {
			files[name] = body
		}
	}
	for name, body := range w.opts.Files {
		files[name] = body
	}
	return files
}

func (w *World) deploy(t testing.TB, r Release) {
	t.Helper()
	cmd := exec.Command("bash", filepath.Join(r.Tree, "scripts", "config-deploy.sh"), w.Dir)
	cmd.Env = testenv.Clean("STRICT_CONFIG_DEPLOY=1", "VORNIK_CTL="+w.ctl(), "HOME="+w.Dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: config-deploy.sh: %v\n%s", r.Name, err, out)
	}
}

func (w *World) ctl() string { return filepath.Join(w.Dir, "bin", "vornikctl") }

// Ctl runs the installation's vornikctl as its administrator and returns what
// it printed. It sees neither this host's Podman nor its services.
func (w *World) Ctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := w.CtlCommand(ctx, args...).CombinedOutput()
	return string(out), err
}

// CtlCommand is the command that Ctl runs, for a test that changes where or
// how it runs.
func (w *World) CtlCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, w.ctl(), args...)
	cmd.Dir = w.Dir
	cmd.Env = testenv.Daemon(filepath.Join(w.Dir, "data"),
		"VORNIK_CONFIG="+filepath.Join(w.Dir, "vornik.yaml"), "VORNIK_CONFIGS_DIR="+w.Configs,
		"VORNIK_API_URL="+w.URL, "VORNIK_API_KEY="+w.AdminKey, "HOME="+w.Dir,
		"TMPDIR="+filepath.Join(w.Dir, "tmp"), "XDG_RUNTIME_DIR="+filepath.Join(w.Dir, "tmp"), "DBUS_SESSION_BUS_ADDRESS=",
		"PATH="+filepath.Join(w.Dir, "path")+string(os.PathListSeparator)+os.Getenv("PATH"))
	return cmd
}

// ProjectInPlace makes the stand-in Podman use the project's folder where it
// is, as a mount does. By default the folder moves into the agent's workspace
// while the agent runs, which hides what happens to it meanwhile. The agent's
// file tools refuse the link this leaves in the workspace: write to the
// project with run_shell.
func (w *World) ProjectInPlace(t testing.TB) {
	t.Helper()
	p := filepath.Join(w.Dir, "path", "stand-in.json")
	b, err := os.ReadFile(p)
	if err == nil {
		err = os.WriteFile(p, []byte(strings.Replace(string(b), "{", `{"projectInPlace": true, `, 1)), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// PodmanKillAll ends every running agent with the daemon, as a power cut
// does. Without it the agents outlive a killed daemon, as containers do.
func (w *World) PodmanKillAll(t testing.TB) {
	t.Helper()
	cmd := exec.Command(filepath.Join(w.Dir, "path", "podman"), "stop-all")
	cmd.Env = testenv.Clean()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stop the agents: %v\n%s", err, out)
	}
}
