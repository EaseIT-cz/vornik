//go:build e2e_journeys

package journeys

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"vornik.io/vornik/internal/testutil/testenv"
	"vornik.io/vornik/test/e2e/hermes"
	"vornik.io/vornik/test/e2e/testbed"
	"vornik.io/vornik/test/standins"
)

// Journey 4 (testing design 19): a machine is lost, and its backup is restored
// on an empty one. A machine is one installation with a database of its own.
// These tests need podman for the database, and pg_dump and psql.
type machine struct {
	*testbed.World
	server *testbed.PostgresServer // nil: SQLite
	db     *sql.DB
}

const (
	savedChat     = 4343 // a Telegram id
	savedStock    = "stockroom"
	savedToken    = "stock-token-of-the-e2e-journey"
	savedNote     = "The winter tyres are kept in the southern shed."
	savedAsk      = "Where are the winter tyres kept?"
	savedFired    = "Lock the back door"
	savedDue      = "Call the frame builder"
	savedReport   = "Write the June sales report"
	savedQuestion = "Choose the poster for the shop window"
	savedCount    = "Count the bikes in the stockroom"
	savedMission  = "Plan the summer sale with me"
	savedWatch    = "Watch the price of the blue bike"
)

var savedFiles = map[string]string{
	"projects/" + savedStock + ".yaml": "projectId: " + savedStock + "\ndisplayName: Stockroom\nswarmId: stock-swarm\ndefaultWorkflowId: " +
		testbed.WorkflowAnswer + "\ndefaultPriority: 50\nmaxConcurrentTasks: 1\nmcp:\n  servers:\n    - name: stock\n      allowed_tools: [count_bikes]\n",
	"workflows/e2e-steps.md": steps(true),
	"swarms/stock-swarm.md": `---
swarmId: stock-swarm
displayName: Stock team
leadRole: worker
roles:
  - name: worker
    description: Counts the stock
    model: ` + testbed.ModelName + `
    count: 1
    runtimePolicy: ephemeral
    systemPrompt: You count the stock.
    runtime:
      image: ghcr.io/easeit-cz/vornik-agent:latest
    permissions:
      allowedTools: [file_read, mcp__stock__count_bikes]
---
`,
}

func savedShell(command string) []testbed.Step {
	return []testbed.Step{{ToolSuffix: "run_shell", Args: map[string]any{"command": command}}}
}

// savedOptions is the installation's configuration. stock is the address of a
// service that answers only to the stored credential.
func savedOptions(server *testbed.PostgresServer, tg *testbed.Telegram, stock string) testbed.Options {
	o := testbed.Options{Enterprise: testbed.HasEnterprise(), Files: savedFiles, Scripts: []testbed.Script{
		{Marker: savedCount, Steps: []testbed.Step{{ToolSuffix: "count_bikes", Args: map[string]any{}}}, Final: testbed.Answer("The stock is counted.")},
		{Marker: apply, Steps: savedShell("cat artifacts/out/colour* > project/fence.txt"), Final: testbed.Answer("The fence is painted.")},
		{Marker: mix, Steps: savedShell("mkdir -p artifacts/out && echo blue > artifacts/out/colour.txt"), Final: testbed.Answer("The paint is mixed.")}}}
	if tg != nil {
		o.Env = tg.Env
	}
	o.Config = func(c string) string {
		_, chat, _ := strings.Cut(c, "\nchat:\n")
		_, endpoint, _ := strings.Cut(chat, "endpoint: ")
		endpoint, _, _ = strings.Cut(endpoint, "\n")
		for old, new := range map[string]string{
			"  enabled: false # SQLite has no memory: internal/memory/repository.go\n": "  enabled: true\n  embedding_endpoint: " + endpoint +
				"\n  embedding_model: \"e2e-embed\"\n  embedding_dimension: 1024\n",
			"telegram:\n  enabled: false\n": fmt.Sprintf("telegram:\n  enabled: %t\n  bot_token: \"1:e2e\"\n  allowed_users:\n    \"%d\": true\n", tg != nil, savedChat),
			"mcp:\n  servers: []\n": "mcp:\n  servers:\n    - name: stock\n      transport: streamable-http\n      url: \"" + stock +
				"\"\n      auth:\n        mode: static\n        value_from: secret://STOCK_TOKEN\n        value_prefix: \"Bearer \"\n",
		} {
			if !strings.Contains(c, old) {
				panic("the testbed's configuration has no " + old)
			}
			c = strings.Replace(c, old, new, 1)
		}
		return server.Config(c)
	}
	return o
}

// newMachine installs this version with an empty database and starts nothing.
func newMachine(t *testing.T, r testbed.Release, server *testbed.PostgresServer, o testbed.Options) *machine {
	t.Helper()
	m := &machine{World: testbed.Install(t, r, o), server: server}
	if server != nil {
		m.UsePostgres(server)
		db, err := sql.Open("postgres", server.DSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		m.db = db
	}
	if err := os.MkdirAll(filepath.Join(m.Dir, "secrets"), 0o700); err != nil { // as the installer does
		t.Fatal(err)
	}
	m.guard(t)
	return m
}

// guard puts a pg_dump and a psql before the host's that pass a call on only
// when it names this test's own server. The host may run a real Vornik.
func (m *machine) guard(t *testing.T) {
	t.Helper()
	for _, name := range []string{"pg_dump", "psql"} {
		script := "#!/bin/sh\necho \"refused: this is not the test's database: $*\" >&2\nexit 97\n"
		if m.server != nil {
			program, err := exec.LookPath(name)
			if err != nil {
				t.Fatalf("this journey needs PostgreSQL's %s: %v", name, err)
			}
			script = "#!/bin/sh\ncase \"$*\" in \"-h 127.0.0.1 -p " + m.port(t) + " -U \"*) exec " + program + " \"$@\";; esac\n" + strings.SplitN(script, "\n", 2)[1]
		}
		if err := os.WriteFile(filepath.Join(m.Dir, "path", name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func (m *machine) port(t *testing.T) string {
	t.Helper()
	port := regexp.MustCompile(`port=(\d+)`).FindStringSubmatch(m.server.DSN)
	if port == nil {
		t.Fatal("the test's server has no port")
	}
	return port[1]
}

// ctl runs vornikctl after a look at the file it reads: the database has to be
// the test's own and every folder below the machine's.
func (m *machine) ctl(t *testing.T, args ...string) (string, error) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(m.Dir, "vornik.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	config := string(b)
	if m.server != nil && !strings.Contains(config, "  host: 127.0.0.1\n  port: "+m.port(t)+"\n  name: vornik\n") {
		t.Fatalf("vornikctl would not reach the test's database:\n%s", config)
	}
	for _, p := range regexp.MustCompile(`(?m)_path: "?([^"\n]*)`).FindAllStringSubmatch(config, -1) {
		if !strings.HasPrefix(p[1], m.Dir) {
			t.Fatalf("vornikctl would use the folder %s", p[1])
		}
	}
	return m.Ctl(args...)
}

func (m *machine) mustCtl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := m.ctl(t, args...)
	if err != nil {
		t.Fatalf("vornikctl %v: %v\n%s", args, err, out)
	}
	return out
}

func (m *machine) waitTask(t *testing.T, project, id, want string) {
	t.Helper()
	testbed.Until(t, "task "+id+" to be "+want, patience, func() string {
		var task struct{ Status string }
		body := call(t, m.World, http.MethodGet, "/api/v1/projects/"+project+"/tasks/"+id, nil, &task)
		if task.Status == want {
			return ""
		}
		return body[:min(len(body), 1500)]
	})
}

func (m *machine) companion(t *testing.T, key, tool string, args map[string]any) string {
	t.Helper()
	status, body := m.CallAs(t, key, http.MethodPost, "/api/v1/mcp/companion", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}}, nil)
	var r struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
	}
	if err := json.Unmarshal([]byte(body), &r); err != nil || status != http.StatusOK || r.Result.IsError || len(r.Result.Content) == 0 {
		t.Fatalf("%s: HTTP %d: %s", tool, status, body)
	}
	return r.Result.Content[0].Text
}

func (m *machine) remind(t *testing.T, text string, at time.Time) {
	t.Helper()
	m.Model.AddScripts(testbed.Script{Marker: text, Final: fmt.Sprintf(
		`{"kind":"one_shot","fire_at_utc":%q,"cron_expr":"","recurrence_until_utc":"","content":%q,"confidence":0.95,"reasoning":"scripted"}`,
		at.UTC().Format(time.RFC3339), text)})
	call(t, m.World, http.MethodPost, "/api/v1/reminders/from-text", map[string]any{"text": text,
		"operator_id": fmt.Sprintf("telegram:%d", savedChat), "channel": "telegram", "channel_ref": fmt.Sprint(savedChat)}, nil)
}

// storeCredential puts an operator's credential into the encrypted store. The
// request's body is the value itself.
func (m *machine) storeCredential(t *testing.T, name, value string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, m.URL+"/api/v1/admin/operator-credentials/"+name, strings.NewReader(value))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+m.AdminKey)
	resp, err := (&http.Client{Timeout: time.Minute, Transport: &http.Transport{Proxy: nil}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("store the credential %s: HTTP %d", name, resp.StatusCode)
	}
}

// download reads a task's result file through the console.
func (m *machine) download(t *testing.T, id string) string {
	t.Helper()
	status, body := m.Call(t, http.MethodGet, "/ui/artifacts/"+id, nil, nil)
	if status != http.StatusOK {
		return fmt.Sprintf("HTTP %d: %.300s", status, body)
	}
	return body
}

// tables is a digest of each row of each table, read from the database itself.
func (m *machine) tables(t *testing.T) map[string][]string {
	t.Helper()
	names, err := m.db.Query(`SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = names.Close() }()
	out := map[string][]string{}
	for names.Next() {
		var name string
		if err := names.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out[name] = []string{}
	}
	for name := range out {
		rows, err := m.db.Query(`SELECT x::text FROM "` + name + `" x`) //nolint:gosec // a name from the database's own catalogue
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			out[name] = append(out[name], row)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		sort.Strings(out[name])
	}
	return out
}

// files is a digest of each file below a folder. Links are named.
func files(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if !d.Type().IsRegular() {
			out[rel] = d.Type().String()
			return nil
		}
		b, err := os.ReadFile(p)
		out[rel] = fmt.Sprintf("%s %x", info.Mode().Perm(), sha256.Sum256(b))
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

// savedStandInErrors are the doctor's errors that the test's own installation
// causes: its Podman is a stand-in without `podman info`, and the daemon
// listens on loopback, where no container could reach it.
var savedStandInErrors = []string{"podman_config", "agent_image_uid", "agent_daemon_reach"}

func (m *machine) doctor(t *testing.T) {
	t.Helper()
	out, _ := m.ctl(t, "doctor", "--json") // it exits 1 because of the stand-ins
	var report struct {
		Checks []struct {
			Name, Status, Message string
			Items                 []string
		}
	}
	if err := json.Unmarshal([]byte(out[max(0, strings.Index(out, "{")):]), &report); err != nil || len(report.Checks) < 20 {
		t.Fatalf("vornikctl doctor: %d checks, %v\n%.2000s", len(report.Checks), err, out)
	}
	count := map[string]int{}
	for _, c := range report.Checks {
		count[c.Status]++
		if c.Status == "ERROR" && !slices.Contains(savedStandInErrors, c.Name) {
			t.Errorf("vornikctl doctor: %s: %s %.600v", c.Name, c.Message, c.Items)
		}
	}
	t.Logf("vornikctl doctor: %d checks: %v", len(report.Checks), count)
}

// content is what the lost machine held.
type content struct {
	done, asking, approval, counted string // tasks
	artifact                        string
	mission, watch                  string
	key, personKey, companionKey    string
	person                          *testbed.Person // with a session on the lost machine
	phone                           *hermes.Phone
}

func use(t *testing.T, m *machine, tg *testbed.Telegram) *content {
	t.Helper()
	x := &content{}
	if testbed.HasEnterprise() { // Community has no door for an operator's credential
		m.storeCredential(t, "STOCK_TOKEN", savedToken)
		x.counted = m.CreateTask(t, savedStock, savedCount+".", "")
		m.waitTask(t, savedStock, x.counted, "COMPLETED")
	}
	x.done = m.CreateTask(t, testbed.Shop, savedReport+".", "")
	x.asking = m.CreateTask(t, testbed.Shop, savedQuestion+".", testbed.WorkflowPlan)
	x.approval = m.CreateTask(t, testbed.Shop, "Make the fence nice.", "e2e-steps")
	m.waitTask(t, testbed.Shop, x.done, "COMPLETED")
	m.waitTask(t, testbed.Shop, x.asking, "AWAITING_INPUT")
	waitApproval(t, m.World, x.approval)
	if err := m.db.QueryRow("SELECT id FROM artifacts WHERE task_id = $1 AND name LIKE '%june-sales%'", x.done).Scan(&x.artifact); err != nil {
		t.Fatalf("the finished task has no june-sales file: %v", err)
	}
	x.mission = m.StartMission(t, testbed.Shop, savedMission+".")
	x.watch = m.StartMission(t, testbed.Shop, savedWatch+".")
	m.WaitMission(t, testbed.Shop, x.mission, func(s testbed.Mission) bool { return s.Status == "WAITING_OPERATOR" && !s.Running })
	m.WaitMission(t, testbed.Shop, x.watch, func(s testbed.Mission) bool { return s.Turn > 0 && !s.Running })

	_, x.key = m.CreateKey(t, testbed.Shop, "till")
	x.person = m.SignIn(t, testbed.Viewer, testbed.Shop)
	id, secret := m.CreateKey(t, testbed.Shop, "sign-in")
	call(t, m.World, http.MethodPost, "/api/v1/operator/accounts/"+x.person.AccountID+"/assign-key", map[string]string{"keyId": id}, nil)
	x.personKey = secret

	code := regexp.MustCompile(`Pairing code:\s+(\S+)`).FindStringSubmatch(m.mustCtl(t, "pair-device", "--label", "Example phone"))
	if code == nil {
		t.Fatal("vornikctl pair-device printed no code")
	}
	x.phone = hermes.NewPhone(m.URL)
	if err := x.phone.Pair(strings.ReplaceAll(code[1], "-", "")); err != nil {
		t.Fatal(err)
	}

	var grant struct{ Secret string }
	out := m.mustCtl(t, "companion", "grant", "--json", "--project", testbed.Shop, "--client", "hermes", "--memory-all")
	if json.Unmarshal([]byte(out[max(0, strings.Index(out, "{")):]), &grant) != nil || grant.Secret == "" {
		t.Fatalf("companion grant: %s", out)
	}
	x.companionKey = grant.Secret
	m.companion(t, x.companionKey, "remember", map[string]any{"content": savedNote, "source_name": "stock.md"})
	testbed.Until(t, "the note to be found", patience, func() string {
		if hits := m.companion(t, x.companionKey, "recall", map[string]any{"query": savedAsk}); !strings.Contains(hits, savedNote) {
			return hits
		}
		return ""
	})

	m.remind(t, savedFired, time.Now().Add(2*time.Second))
	testbed.Until(t, "the first reminder", patience, func() string {
		if len(tg.Sent(savedFired)) == 1 {
			return ""
		}
		return "nothing"
	})
	return x
}

// TestBackupRestoredOnAnEmptyMachine: an installation in use is backed up
// while it runs, and lost. Its backup is restored into an empty folder with
// another path and an empty database, and the person carries on there.
func TestBackupRestoredOnAnEmptyMachine(t *testing.T) {
	r := testbed.ThisTree(t, testbed.HasEnterprise())
	tg := testbed.NewTelegram(t)
	stock := standins.NewMCPServer("stock", standins.Tool{Name: "count_bikes", Description: "Counts the bikes",
		Handle: func(string, json.RawMessage) (any, error) { return map[string]int{"bikes": 19}, nil }})
	stock.Token(savedToken, "shop")
	service := httptest.NewServer(stock)
	defer service.Close()
	stockURL := service.URL + "/mcp"

	oldServer := testbed.Postgres(t)
	old := newMachine(t, r, oldServer, savedOptions(oldServer, tg, stockURL))
	old.StartAgain(t)
	x := use(t, old, tg)
	report := old.download(t, x.artifact)
	if !strings.Contains(report, "Blue | 12") {
		t.Fatalf("the report on the first machine reads %q", report)
	}
	usedBefore := len(stock.CallsBy("shop"))
	if x.counted != "" && usedBefore != 1 {
		t.Fatalf("the first machine used the service %d times, want once", usedBefore)
	}

	// The machine is lost between the backup and the reminder.
	due := time.Now().Add(75 * time.Second)
	old.remind(t, savedDue, due)
	was := old.tables(t)
	wasFiles := map[string]map[string]string{}
	for _, dir := range []string{"artifacts", "workspaces", "secrets", "configs"} {
		wasFiles[dir] = files(t, filepath.Join(old.Dir, dir))
	}
	archive := filepath.Join(t.TempDir(), "vornik.tgz")
	begin := time.Now()
	t.Logf("%s", old.mustCtl(t, "backup", "--restorable", "--out", archive))
	took := time.Since(begin)
	old.Kill()
	if n := len(tg.Sent(savedDue)); n != 0 {
		t.Fatal("the reminder went out before the machine was lost; this host needs a longer notice")
	}

	newServer := testbed.Postgres(t)
	m := newMachine(t, r, newServer, savedOptions(newServer, tg, stockURL))
	bringConfigs(t, m, archive)
	begin = time.Now()
	out := m.mustCtl(t, "restore", "--from", archive, "--force")
	t.Logf("backup %s, restore %s\n%s", took.Round(10*time.Millisecond), time.Since(begin).Round(10*time.Millisecond), out)

	same(t, was, m.tables(t), old.Dir, m.Dir)
	for dir, want := range wasFiles {
		got := files(t, filepath.Join(m.Dir, dir))
		if len(want) == 0 {
			t.Errorf("the first machine had nothing in %s, so nothing was compared", dir)
		}
		moved := 0
		for name, digest := range want {
			if got[name] != digest {
				// The two ends of a task's worktree name the folder they are
				// in; the waiting task goes on only when they are right.
				if n := filepath.ToSlash(name); got[name] != "" && dir == "workspaces" && worktreeEnd.MatchString(n) {
					moved++
					continue
				}
				t.Errorf("%s/%s is %q, was %q", dir, name, got[name], digest)
			}
		}
		t.Logf("%s: %d files compared, %d ends of worktrees moved", dir, len(want)-moved, moved)
	}

	m.StartAgain(t)
	m.doctor(t)
	carryOn(t, m, x, tg, report)
	if x.counted != "" {
		m.waitTask(t, savedStock, m.CreateTask(t, savedStock, savedCount+".", ""), "COMPLETED")
		if n := len(stock.CallsBy("shop")); n != usedBefore+1 {
			t.Errorf("the service was used %d times with the stored credential on the new machine, want once", n-usedBefore)
			for _, line := range strings.Split(m.LogTail(1<<20), "\n") {
				if strings.Contains(line, `"component":"mcp`) || strings.Contains(line, "STOCK_TOKEN") {
					t.Logf("%.400s", line)
				}
			}
		}
	}
}

// bringConfigs is the step a person does by hand: a restore leaves the
// configuration in the archive alone, and says so.
func bringConfigs(t *testing.T, m *machine, archive string) {
	t.Helper()
	if err := os.RemoveAll(m.Configs); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("tar", "-xzf", archive, "-C", m.Dir, "configs")
	cmd.Env = testenv.Clean()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// moving are tables a running daemon writes by itself between the look at the
// first machine and the dump.
var moving = []string{"daemon_leader_locks"}

var worktreeEnd = regexp.MustCompile(`^[^/]+/(\.worktrees/[^/]+/\.git|\.git/worktrees/[^/]+/gitdir)$`)

func same(t *testing.T, was, is map[string][]string, oldDir, newDir string) {
	t.Helper()
	total, filled := 0, 0
	for table, before := range was {
		if slices.Contains(moving, table) {
			continue
		}
		if total += len(before); len(before) > 0 {
			filled++
		}
		have := map[string]int{}
		for _, row := range is[table] {
			have[row]++
			if strings.Contains(row, oldDir) {
				t.Logf("%s still names the first machine's folder: %.400s", table, row)
			}
		}
		if len(before) != len(is[table]) {
			t.Errorf("%s: %d rows, were %d", table, len(is[table]), len(before))
		}
		for _, row := range before {
			if have[row]--; have[row] < 0 {
				// Only the files moved; a step's temporary folder is gone.
				moved := strings.ReplaceAll(row, oldDir+"/artifacts/", newDir+"/artifacts/")
				if have[moved] > 0 {
					have[moved]--
					continue
				}
				t.Errorf("%s: this row is not there: %.60s, %s", table, row, difference(moved, is[table]))
			}
		}
	}
	t.Logf("%d rows in %d of %d tables compared", total, filled, len(was))
}

// difference is where the row that is most like want leaves it.
func difference(want string, rows []string) string {
	at, best := -1, ""
	for _, row := range rows {
		n := 0
		for n < min(len(row), len(want)) && row[n] == want[n] {
			n++
		}
		if n > at {
			at, best = n, row
		}
	}
	from := max(0, at-80)
	return fmt.Sprintf("want …%.300s… have …%.300s…", want[min(from, len(want)):], best[min(from, len(best)):])
}

// carryOn does what the person came back for.
func carryOn(t *testing.T, m *machine, x *content, tg *testbed.Telegram, report string) {
	t.Helper()
	shop := "/api/v1/projects/" + testbed.Shop
	if status, _ := m.Get(t, x.person, "/ui/tasks/"+x.done); testbed.HasEnterprise() && status != http.StatusOK {
		t.Errorf("the session from the first machine: HTTP %d", status)
	}
	again := m.SignInAgain(t, x.person, x.personKey)
	if status, body := m.Get(t, again, shop+"/tasks/"+x.done); status != http.StatusOK || !strings.Contains(body, "COMPLETED") {
		t.Errorf("the person signs in again and reads the old task: HTTP %d %.300s", status, body)
	}
	if status, body := m.CallAs(t, x.key, http.MethodGet, shop+"/tasks", nil, nil); status != http.StatusOK {
		t.Errorf("the old API key: HTTP %d %s", status, body)
	}
	if got := m.download(t, x.artifact); got != report {
		t.Errorf("the old result's file reads %q, was %q", got, report)
	}
	if hits := m.companion(t, x.companionKey, "recall", map[string]any{"query": savedAsk}); !strings.Contains(hits, savedNote) {
		t.Errorf("the note is not found: %s", hits)
	}
	if out := m.mustCtl(t, "devices", "list"); !strings.Contains(out, "Example phone") {
		t.Errorf("the phone is not listed: %s", out)
	}
	x.phone.MoveTo(m.URL)
	if _, err := x.phone.Pending(); err != nil {
		t.Errorf("the paired phone: %v", err)
	}

	approve(t, m.World, x.approval)
	m.waitTask(t, testbed.Shop, x.approval, "COMPLETED")
	// Its second step read the file its first step made on the first machine.
	if b, err := os.ReadFile(filepath.Join(m.Dir, "workspaces", testbed.Shop, "fence.txt")); err != nil || string(b) != "blue\n" {
		t.Errorf("the step after the approval found %q, %v; want the first step's file", b, err)
	}

	var list struct {
		Messages []struct {
			ID   string `json:"id"`
			Kind string `json:"message_kind"`
		}
	}
	body := call(t, m.World, http.MethodGet, shop+"/tasks/"+x.asking+"/messages", nil, &list)
	at := slices.IndexFunc(list.Messages, func(l struct {
		ID   string `json:"id"`
		Kind string `json:"message_kind"`
	}) bool {
		return l.Kind == "checkpoint"
	})
	if at < 0 {
		t.Fatalf("no question in %s", body)
	}
	m.Model.AddScripts(testbed.Script{Marker: savedQuestion, Final: `{"message":"The blue poster it is.","plan":{"steps":["worker"]}}`}) // the lead asked; now it plans
	call(t, m.World, http.MethodPost, shop+"/tasks/"+x.asking+"/messages/"+list.Messages[at].ID+"/answer",
		map[string]any{"content": "The blue one", "choice": "option-1"}, nil)
	m.waitTask(t, testbed.Shop, x.asking, "COMPLETED")

	asked := m.WaitMission(t, testbed.Shop, x.mission, func(testbed.Mission) bool { return true })
	if asked.Status != "WAITING_OPERATOR" {
		t.Errorf("the mission is %s, was waiting for an answer", asked.Status)
	}
	call(t, m.World, http.MethodPost, shop+"/missions/"+x.mission+"/say", map[string]any{"text": "July"}, nil)
	m.WaitMission(t, testbed.Shop, x.mission, func(s testbed.Mission) bool {
		return s.Status == "ACTIVE" && !s.Running && s.Turn > asked.Turn
	})
	if s := m.WaitMission(t, testbed.Shop, x.watch, func(testbed.Mission) bool { return true }); s.Status != "ACTIVE" {
		t.Errorf("the other mission is %s", s.Status)
	}

	testbed.Until(t, "the reminder", patience, func() string {
		if len(tg.Sent(savedDue)) > 0 {
			return ""
		}
		return "nothing"
	})
	time.Sleep(35 * time.Second) // one more look of the daemon at what is due
	if due, fired := len(tg.Sent(savedDue)), len(tg.Sent(savedFired)); due != 1 || fired != 1 {
		t.Errorf("the reminder arrived %d times and the one from before the backup %d times, want once each", due, fired)
	}
	if f := m.Model.Failures(); len(f) > 0 {
		t.Errorf("the scripted model could not follow a script: %v", f)
	}
}
