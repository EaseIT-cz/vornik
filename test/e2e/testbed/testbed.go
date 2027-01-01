//go:build e2e_http || e2e_ui

// Package testbed starts a real Vornik daemon for a test: SQLite, a scripted
// model, the stand-in services a test asks for, and example data for the
// states a customer meets. No model, account, network or Podman is needed
// (testing design 19, section 18; GitHub #1381).
//
//	//go:build e2e_http
//
//	func TestMain(m *testing.M) { os.Exit(testenv.Main(m, testbed.Main)) }
//
//	func TestATaskEnds(t *testing.T) {
//		w := testbed.Start(t, testbed.Options{Scripts: []testbed.Script{{
//			Marker: "count the bikes", // text that is in the prompt
//			Final:  testbed.Answer("There are 12 bikes."),
//		}}})
//		id := w.CreateTask(t, testbed.Shop, "Please count the bikes.", "")
//		w.WaitTask(t, id, "COMPLETED")
//	}
//
// What is real: the daemon program as it ships (either edition), its
// configuration files, the agent program that runs a step, and every HTTP
// call between them. What is not: the model (it says what the script says),
// and Podman (fakepodman/main.go says what that leaves out). An agent's
// run_shell runs on this host as you: script harmless commands only.
//
// World.LogTail is the daemon's log, World.AgentLogs what the agents printed;
// VORNIK_E2E_KEEP=<folder> keeps both after a failure.
package testbed

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/testutil/testenv"
	"vornik.io/vornik/test/e2e/hermes"
)

// Script and Step are the scripted model's plan for the conversations that
// contain Script.Marker (test/e2e/hermes/llmstub.go).
type (
	Script = hermes.Script
	Step   = hermes.ScriptStep
)

// ModelName is the scripted model. It has a price, so cost pages show numbers.
const ModelName = "e2e-scripted"

// Options choose what Start brings up. The zero value is the Community
// edition with the example projects and nothing in them.
type Options struct {
	// Enterprise starts the Enterprise program, with browser sign-in through
	// a provider configured (SignIn makes the session such a sign-in ends in).
	Enterprise bool
	// Empty is an installation as the installer leaves it: no project.
	Empty bool
	// Scripts are the model's plans, before those of the example data.
	Scripts []Script
	// Config changes the daemon's configuration file before the start.
	Config func(yaml string) string
	// Files are further files of the configuration tree, such as
	// "projects/garden.yaml" or "workflows/x.md".
	Files map[string]string
	// Env are further variables of the daemon.
	Env []string
}

// World is one running daemon and what stands around it.
type World struct {
	URL      string // http://127.0.0.1:<port>
	AdminKey string // an API key with every right
	Dir      string // everything of this daemon lies below it
	Configs  string // the configuration tree
	Database string // the SQLite file
	Model    *hermes.LLMStub

	postgres *PostgresServer // nil: the SQLite file (UsePostgres)
	opts     Options
	model    *httptest.Server
	binaries *binaries
	cmd      *exec.Cmd
	exited   chan struct{}
	log      *os.File
}

// Start brings a daemon up and stops it when the test ends. When the test
// failed it prints the end of the daemon's log.
func Start(t testing.TB, o Options) *World {
	t.Helper()
	w, err := New(o)
	if w != nil {
		t.Cleanup(func() { w.Close(t.Failed()) })
	}
	if err != nil {
		t.Fatalf("testbed: %v", err)
	}
	return w
}

// New is Start for a TestMain: one daemon for a package. The caller calls
// Close, also when New returns a World with an error.
func New(o Options) (w *World, err error) {
	bin, err := build(o.Enterprise)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "vornik-testbed-*")
	if err != nil {
		return nil, err
	}
	w = &World{Dir: dir, Configs: filepath.Join(dir, "configs"), Database: filepath.Join(dir, "vornik.db"),
		AdminKey: "sk-vornik-e2e-administrator-0123456789", opts: o, binaries: bin}
	w.Model = &hermes.LLMStub{Final: Answer("Done."), Usage: hermes.StubUsage{Prompt: 1200, Completion: 300}}
	w.Model.SetScripts(append(append([]Script(nil), o.Scripts...), exampleScripts()...)...)
	w.model = httptest.NewServer(w.Model)
	port, err := freePort()
	if err != nil {
		return w, err
	}
	w.URL = fmt.Sprintf("http://127.0.0.1:%d", port)
	if err := w.layOut(port); err != nil {
		return w, err
	}
	return w, w.start()
}

// layOut writes what an installer and an operator write before the first start.
func (w *World) layOut(port int) error {
	deploy := exec.Command("bash", filepath.Join(repoRoot(), "scripts", "config-deploy.sh"), w.Dir)
	deploy.Env = testenv.Clean("STRICT_CONFIG_DEPLOY=1")
	if out, err := deploy.CombinedOutput(); err != nil {
		return fmt.Errorf("deploy the shipped configuration: %w\n%s", err, out)
	}
	files := map[string]string{}
	if !w.opts.Empty {
		for name, body := range exampleFiles {
			files[name] = body
		}
	}
	for name, body := range w.opts.Files {
		files[name] = body
	}
	pricing, err := os.ReadFile(filepath.Join(w.Configs, "pricing.yaml"))
	if err != nil {
		return err
	}
	files["pricing.yaml"] = strings.Replace(string(pricing), "\nmodels:\n",
		"\nmodels:\n  "+ModelName+": { input: 2.00, output: 6.00 }\n", 1)
	config := w.config(port)
	if w.opts.Config != nil {
		config = w.opts.Config(config)
	}
	files["../vornik.yaml"] = config
	standIn, _ := json.Marshal(map[string]string{
		"entrypoint": filepath.Join(repoRoot(), "images", "vornik-agent", "entrypoint.sh"), "tools": w.binaries.tools})
	files["../path/stand-in.json"] = string(standIn)
	if err := os.MkdirAll(filepath.Join(w.Configs, "projects"), 0o755); err != nil {
		return err
	}
	for name, body := range files {
		p := filepath.Join(w.Configs, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Join(w.Dir, "tmp"), 0o755); err != nil {
		return err
	}
	// A hard link or copy, not a symbolic link: the stand-in finds its state
	// beside its own path.
	return copyProgram(w.binaries.podman, filepath.Join(w.Dir, "path", "podman"))
}

func (w *World) config(port int) string {
	providers := ""
	if w.opts.Enterprise {
		// Never contacted: SignIn makes the session itself, because the daemon
		// refuses an identity provider on a loopback address.
		providers = "  providers:\n    github:\n      client_id: \"e2e\"\n      client_secret: \"e2e\"\n"
	}
	dispatcher := "" // an installation that is set up names the project of its assistant
	if !w.opts.Empty {
		dispatcher = "  dispatcher_project_id: \"" + Shop + "\"\n"
	}
	return strings.NewReplacer("{{dispatcher}}", dispatcher, "{{port}}", fmt.Sprint(port), "{{dir}}", w.Dir, "{{url}}", w.URL,
		"{{key}}", w.AdminKey, "{{model}}", w.model.URL+"/v1", "{{modelName}}", ModelName, "{{providers}}", providers).Replace(daemonConfig)
}

const daemonConfig = `server:
  address: "127.0.0.1:{{port}}"
  read_timeout: 30s
  write_timeout: 360s
database:
  driver: sqlite
  path: "{{dir}}/vornik.db"
storage:
  artifacts_path: "{{dir}}/artifacts"
artifacts:
  artifacts_path: "{{dir}}/artifacts"
scheduler:
  max_concurrent_tasks: 3
  lease_timeout: 5m
logging:
  level: debug
  format: text
api:
  auth_enabled: true
  api_keys: ["{{key}}"]
admin:
  enabled: true
  allowed_keys: ["{{key}}"]
auth:
  external_base_url: "{{url}}"
  session:
    credential_exchange: true
    allow_insecure_exchange: true
{{providers}}metrics:
  enabled: false
tracing:
  enabled: false
chat:
  enabled: true
  provider: http
  endpoint: "{{model}}"
  api_key: "stub"
  model: "{{modelName}}"
  context_size: 65536
memory:
  enabled: false # SQLite has no memory: internal/memory/repository.go
telegram:
  enabled: false
{{dispatcher}}missions:
  enabled: true
runtime:
  userns_mode: ""
  run_as_user: ""
  project_workspace_path: "{{dir}}/workspaces"
  agent_llm:
    endpoint: "{{url}}/api/v1"
    model: "{{modelName}}"
mcp:
  servers: []
`

func (w *World) start() error {
	// The first write to a new SQLite file waits for the disk. On a busy host it
	// took longer than the daemon's limit of 5 s (#1381), so the file exists
	// when the daemon opens it.
	if _, err := os.Stat(w.Database); os.IsNotExist(err) {
		db, err := sqlite.Connect(context.Background(), sqlite.FixtureConfig(w.Database))
		if err != nil {
			return err
		}
		if err := db.Close(); err != nil {
			return err
		}
	}
	log, err := os.OpenFile(filepath.Join(w.Dir, "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(w.binaries.daemon)
	cmd.Dir = w.Dir
	env := append([]string{
		"VORNIK_CONFIG=" + filepath.Join(w.Dir, "vornik.yaml"),
		"VORNIK_CONFIGS_DIR=" + w.Configs,
		"HOME=" + w.Dir, // no operator's git identity, credentials or configuration
		"TMPDIR=" + filepath.Join(w.Dir, "tmp"),
		"PATH=" + filepath.Join(w.Dir, "path") + string(os.PathListSeparator) + os.Getenv("PATH"),
	}, w.binaries.env...)
	cmd.Env = testenv.Daemon(filepath.Join(w.Dir, "data"), append(env, w.opts.Env...)...)
	cmd.Stdout, cmd.Stderr = log, log
	endWithTest(cmd)
	exited, started := make(chan struct{}), make(chan error)
	go func() {
		runtime.LockOSThread() // endWithTest needs the starting thread to outlive the daemon
		err := cmd.Start()
		started <- err
		if err == nil {
			_ = cmd.Wait()
			close(exited)
		}
	}()
	if err := <-started; err != nil {
		return err
	}
	w.cmd, w.log, w.exited = cmd, log, exited
	deadline := time.Now().Add(2 * time.Minute) // as the e2e_http lane: a full gate slows the migrations
	for time.Now().Before(deadline) {
		select {
		case <-w.exited:
			return fmt.Errorf("the daemon ended before it was ready:\n%s", w.LogTail(60))
		default:
		}
		if resp, err := client.Get(w.URL + "/readyz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the daemon was not ready in 2 minutes:\n%s", w.LogTail(60))
}

// Stop ends the daemon as a service manager does and keeps its data; with
// StartAgain it is a restart.
func (w *World) Stop() {
	if w.cmd == nil {
		return
	}
	_ = w.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-w.exited:
	case <-time.After(20 * time.Second):
		_ = w.cmd.Process.Kill()
		<-w.exited
	}
	_ = w.log.Close()
	w.cmd = nil
}

// StopService is Stop as systemd does it for a unit without KillMode: the
// daemon's own helper processes, here each `podman wait`, get SIGTERM in the
// same moment as the daemon (#1688). With containersToo each container ends
// too, as it does when its conmon is in the service's cgroup, the case on a
// rootless install. It reports how many waits it signalled.
func (w *World) StopService(containersToo bool) (helpers int) {
	var ended []string
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, stat := range stats {
		dir := filepath.Dir(stat)
		b, _ := os.ReadFile(stat)
		args, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
		_, rest, _ := strings.Cut(string(b), ") ") // state, parent, ...
		f := strings.Fields(rest)
		if len(f) < 2 || f[1] != strconv.Itoa(w.cmd.Process.Pid) || !strings.Contains(string(args), "podman\x00wait\x00") {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(dir)); err == nil && syscall.Kill(pid, syscall.SIGTERM) == nil {
			helpers++
			a := strings.Split(strings.TrimRight(string(args), "\x00"), "\x00")
			ended = append(ended, a[len(a)-1])
		}
	}
	if containersToo {
		for _, id := range ended {
			_ = exec.Command(filepath.Join(w.Dir, "path", "podman"), "stop", id).Start()
		}
	}
	w.Stop()
	return helpers
}

// Kill ends the daemon at once, as a power cut does.
func (w *World) Kill() {
	if w.cmd != nil {
		_ = w.cmd.Process.Kill()
		<-w.exited
		_ = w.log.Close()
		w.cmd = nil
	}
}

// Freeze stops the daemon's process where it stands, as a host that hangs
// does; Thaw lets it go on. Its agents go on meanwhile.
func (w *World) Freeze() { _ = w.cmd.Process.Signal(syscall.SIGSTOP) }

// Thaw ends Freeze.
func (w *World) Thaw() { _ = w.cmd.Process.Signal(syscall.SIGCONT) }

// StartAgain starts the stopped daemon on the same data.
func (w *World) StartAgain(t testing.TB) {
	t.Helper()
	if err := w.start(); err != nil {
		t.Fatalf("testbed: start again: %v", err)
	}
}

// Close ends everything and removes the folder. failed prints the end of the
// daemon's log, and keeps the folder's logs where VORNIK_E2E_KEEP says.
func (w *World) Close(failed bool) {
	if os.Getenv("GOCOVERDIR") != "" {
		w.Stop() // a killed daemon writes no coverage
	}
	w.Kill()
	if w.model != nil { // nil when New failed before it
		w.model.Close()
	}
	stopAgents := exec.Command(filepath.Join(w.Dir, "path", "podman"), "stop-all")
	stopAgents.Env = testenv.Clean()
	_ = stopAgents.Run()
	if failed {
		fmt.Fprintf(os.Stderr, "testbed: the end of the daemon's log:\n%s\n", w.LogTail(200))
		if keep := os.Getenv("VORNIK_E2E_KEEP"); keep != "" {
			w.keep(filepath.Join(keep, filepath.Base(w.Dir)))
		}
	}
	_ = os.RemoveAll(w.Dir)
}

func (w *World) keep(dir string) {
	_ = os.MkdirAll(dir, 0o755)
	if b, err := os.ReadFile(filepath.Join(w.Dir, "daemon.log")); err == nil {
		_ = os.WriteFile(filepath.Join(dir, "daemon.log"), b, 0o600)
	}
	for name, text := range w.AgentLogs() {
		_ = os.WriteFile(filepath.Join(dir, "agent-"+name), []byte(text), 0o600)
	}
}

// AgentLogs is what each agent printed, by log name.
func (w *World) AgentLogs() map[string]string {
	out := map[string]string{}
	ended, _ := filepath.Glob(filepath.Join(w.Dir, "path", "logs", "*.log"))
	running, _ := filepath.Glob(filepath.Join(w.Dir, "path", "containers", "*", "log"))
	for _, p := range append(ended, running...) {
		name := filepath.Base(p)
		if name == "log" {
			name = "running-" + filepath.Base(filepath.Dir(p))[:8] + ".log"
		}
		if b, err := os.ReadFile(p); err == nil {
			out[name] = string(b)
		}
	}
	return out
}

// LogTail is the last n lines of the daemon's log.
func (w *World) LogTail(n int) string {
	b, _ := os.ReadFile(filepath.Join(w.Dir, "daemon.log"))
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// DB opens the daemon's database for a test that reads or writes rows no door
// gives it. It is closed with the test.
func (w *World) DB(t testing.TB) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", w.Database+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(20000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// client reaches loopback only, so a proxy of the host is never asked.
var client = &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{Proxy: nil}}

// Call sends a JSON request with the administrator's key and decodes the
// answer into out (nil: ignored). It returns the status and the body.
func (w *World) Call(t testing.TB, method, path string, in, out any) (int, string) {
	t.Helper()
	return w.CallAs(t, w.AdminKey, method, path, in, out)
}

// CallAs is Call with another key.
func (w *World) CallAs(t testing.TB, key, method, path string, in, out any) (int, string) {
	t.Helper()
	status, body, err := w.call(key, method, path, in, out)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", method, path, err, body)
	}
	return status, body
}

func (w *World) call(key, method, path string, in, out any) (int, string, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, "", err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, w.URL+path, body)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return resp.StatusCode, string(raw), err
	}
	if out != nil && resp.StatusCode < 300 {
		err = json.Unmarshal(raw, out)
	}
	return resp.StatusCode, string(raw), err
}

// Ready is what /readyz says, also when it is not ready.
func (w *World) Ready() (status int, body string, err error) {
	return w.call(w.AdminKey, http.MethodGet, "/readyz", nil, nil)
}

// must is Call for a request that has to succeed.
func (w *World) must(t testing.TB, method, path string, in, out any) {
	t.Helper()
	if status, body := w.Call(t, method, path, in, out); status >= 300 {
		t.Fatalf("%s %s: HTTP %d: %s", method, path, status, body)
	}
}

// Until waits for a condition; what names it in the failure. cond returns ""
// when it holds, or what it saw instead.
func Until(t testing.TB, what string, limit time.Duration, cond func() string) {
	t.Helper()
	saw, deadline := cond(), time.Now().Add(limit)
	for saw != "" {
		if time.Now().After(deadline) {
			t.Fatalf("waited %s for %s; last seen: %s", limit, what, saw)
		}
		time.Sleep(50 * time.Millisecond)
		saw = cond()
	}
}

// freePort returns a port below the range that Linux gives to outgoing
// connections (32768 and up). From that range, another program's connection
// took the port of a killed daemon before it started again (2026-12-28,
// TestKilledWhileTheModelAnswers).
func freePort() (int, error) {
	var last error
	for range 50 {
		port := 20000 + rand.IntN(12000)
		l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			last = err
			continue
		}
		return port, l.Close()
	}
	return 0, fmt.Errorf("no free port between 20000 and 32000: %w", last)
}

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(file))))
}

// program is one edition of the daemon.
type program struct {
	pkg, ldflags string
	env          []string
}

var (
	community  = &program{pkg: "./cmd/vornik"}
	enterprise *program // nil in the Community tree
)

// HasEnterprise says whether this tree has the Enterprise program.
func HasEnterprise() bool { return enterprise != nil }

type binaries struct {
	daemon, podman, tools string
	env                   []string
}

var built struct {
	sync.Mutex
	dir  string
	done map[string]error
}

// Main runs a package's tests and then removes the programs built for them.
// Give it to testenv.Main.
func Main(m *testing.M) int {
	defer func() {
		if built.dir != "" {
			_ = os.RemoveAll(built.dir)
		}
	}()
	return m.Run()
}

// build makes the programs once for a test binary.
func build(ee bool) (*binaries, error) {
	p := community
	if ee {
		if p = enterprise; p == nil {
			return nil, fmt.Errorf("this tree has no Enterprise program")
		}
	}
	built.Lock()
	defer built.Unlock()
	if built.dir == "" {
		dir, err := os.MkdirTemp("", "vornik-testbed-bin-*")
		if err != nil {
			return nil, err
		}
		built.dir, built.done = dir, map[string]error{}
	}
	daemon := []string{}
	if os.Getenv("GOCOVERDIR") != "" { // the coverage lane, as wizard_lifecycle_test.go
		daemon = append(daemon, "-cover", "-coverpkg=./...", "-covermode=atomic")
	}
	b := &binaries{daemon: filepath.Join(built.dir, filepath.Base(p.pkg)), podman: filepath.Join(built.dir, "podman"),
		tools: filepath.Join(built.dir, "tools"), env: p.env}
	for _, make := range []struct {
		out  string
		args []string
	}{
		{b.daemon, append(daemon, "-ldflags", p.ldflags, p.pkg)},
		{b.podman, []string{"-tags", "e2e_http", "./test/e2e/testbed/fakepodman"}},
		{filepath.Join(b.tools, "vornik-agent-helper"), []string{"./cmd/agent-helper"}},
		{filepath.Join(b.tools, "mcp-bridge"), []string{"./cmd/mcp-bridge"}},
	} {
		err, done := built.done[make.out]
		if !done {
			cmd := exec.Command("go", append([]string{"build", "-o", make.out}, make.args...)...)
			cmd.Dir, cmd.Env = repoRoot(), testenv.Clean()
			var out []byte
			if out, err = cmd.CombinedOutput(); err != nil {
				err = fmt.Errorf("go build %v: %w\n%s", make.args, err, out)
			}
			built.done[make.out] = err
		}
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}

func copyProgram(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, b, 0o755) //nolint:gosec // a program has to be executable
}
