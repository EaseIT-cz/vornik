//go:build e2e_journeys

package journeys

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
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

	"vornik.io/vornik/test/e2e/hermes"
	"vornik.io/vornik/test/e2e/testbed"
)

// previousRelease is the version customers upgrade from. Raise it with each
// release, or set VORNIK_E2E_FROM. For the Enterprise edition, whose releases
// are not public, VORNIK_E2E_FROM_ENTERPRISE_TREE names a checkout of its tag.
const previousRelease = "2026.12.7"

const patience = 3 * time.Minute

func enterpriseTree() string { return os.Getenv("VORNIK_E2E_FROM_ENTERPRISE_TREE") }

func from(t *testing.T, ee bool) testbed.Release {
	version := previousRelease
	if v := os.Getenv("VORNIK_E2E_FROM"); v != "" {
		version = v
	}
	if !ee {
		return testbed.Published(t, version)
	}
	return testbed.Tree(t, version+" enterprise", enterpriseTree(), true)
}

// oldConfig is the operator's file as the previous release takes it, with
// settings whose meaning changed since: they must not stop the start.
func oldConfig(config string) string {
	before, after, _ := strings.Cut(config, "missions:\n  enabled: true\n")
	config = before + after
	config = strings.Replace(config, "chat:\n", "chat:\n  prompt_cache_mode: prefix\n", 1)
	return strings.Replace(config, "runtime:\n", "runtime:\n  warm_pool:\n    enabled: true\n", 1)
}

const person = 4242 // a Telegram id

func withTelegram(config string) string {
	return strings.Replace(config, "telegram:\n  enabled: false\n", fmt.Sprintf(`telegram:
  enabled: true
  bot_token: "1:e2e"
  allowed_users:
    "%d": true
steering_operator_alert:
  channel: telegram
  session: "%d"
`, person, person), 1)
}

func withMemory(config string) string {
	head, rest, _ := strings.Cut(config, "memory:\n")
	_, rest, _ = strings.Cut(rest, "\n")
	endpoint := strings.SplitN(strings.SplitN(config, "chat:\n", 2)[1], "endpoint: ", 2)[1]
	endpoint, _, _ = strings.Cut(endpoint, "\n")
	return head + "memory:\n  enabled: true\n  embedding_endpoint: " + endpoint +
		"\n  embedding_model: \"e2e-embed\"\n  embedding_dimension: 1024\n" + rest
}

// installation is what a customer has before the upgrade.
type installation struct {
	done, failed, asking, approval string // tasks
	key, companionKey              string
	person                         *testbed.Person
	phone                          *hermes.Phone
	helperKey                      string // Postgres: an assistant that sets Vornik up
}

const (
	reminderDue    = "Water the plants on the balcony"
	reminderCtl    = "Book the van for the fair"
	reminderLater  = "Order new brake pads"
	note           = "The blue bikes are stored in the northern cellar."
	noteQuestion   = "Where are the blue bikes stored?"
	markStrict     = "Count the frames in the cellar"
	markReport     = "Write the June sales report"
	markQuestion   = "Choose the poster for the shop window"
	afterTheUpdate = "Say hello after the update"
	heldBack       = "The till's code is written on the receipt."
)

func reminderScript(text string, at time.Time) testbed.Script {
	return testbed.Script{Marker: text, Final: fmt.Sprintf(
		`{"kind":"one_shot","fire_at_utc":%q,"cron_expr":"","recurrence_until_utc":"","content":%q,"confidence":0.95,"reasoning":"scripted"}`,
		at.UTC().Format(time.RFC3339), text)}
}

// fill uses the installation as its owner does. Memory and reminders exist
// on Postgres only.
func fill(t *testing.T, w *testbed.World, postgres bool) *installation {
	t.Helper()
	x := &installation{}
	x.done = w.CreateTask(t, testbed.Shop, markReport+".", "")
	x.failed = w.CreateTask(t, testbed.Shop, markStrict+".", testbed.WorkflowStrict)
	x.asking = w.CreateTask(t, testbed.Shop, markQuestion+".", testbed.WorkflowPlan)
	x.approval = w.CreateTask(t, testbed.Shop, "Put the June report on the web page.", testbed.WorkflowRelease)
	waitTask(t, w, x.done, "COMPLETED")
	waitTask(t, w, x.failed, "FAILED")
	waitTask(t, w, x.asking, "AWAITING_INPUT")
	waitApproval(t, w, x.approval)

	_, x.key = w.CreateKey(t, testbed.Shop, "till")
	x.person = w.SignIn(t, testbed.Viewer, testbed.Shop)
	x.phone = pair(t, w)

	grant := []string{"companion", "grant", "--json", "--project", testbed.Shop, "--client", "hermes"}
	if postgres {
		grant = append(grant, "--memory-all")
	}
	var g struct{ Secret string }
	if out := ctl(t, w, grant...); json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &g) != nil || g.Secret == "" {
		t.Fatalf("companion grant: %s", out)
	}
	x.companionKey = g.Secret
	if postgres {
		companion(t, w, x.companionKey, "remember", map[string]any{"content": note, "source_name": "stock.md"})
		testbed.Until(t, "the note to be found", patience, func() string {
			if hits := companion(t, w, x.companionKey, "recall", map[string]any{"query": noteQuestion}); !strings.Contains(hits, note) {
				return hits
			}
			return ""
		})
		remind(t, w, reminderLater, time.Now().Add(30*24*time.Hour))
		x.askThePhone(t, w)
	}
	return x
}

// askThePhone lets a connected assistant set up a project, and leaves two of
// its requests waiting on the phone: a widening change and a credential.
func (x *installation) askThePhone(t *testing.T, w *testbed.World) {
	t.Helper()
	ctl(t, w, "agent", "connect", "generic", "--print", "--accept-shared-user", "--namespace", "helper", "--url", w.URL)
	key, err := os.ReadFile(filepath.Join(w.Dir, ".config", "vornik", "agents", "helper.key"))
	if err != nil {
		t.Fatal(err)
	}
	x.helperKey = strings.TrimSpace(string(key))
	api := func(name string) {
		companion(t, w, x.helperKey, "add_api", map[string]any{"project": "books", "name": name, "base_url": "https://" + name + ".example.com/v1",
			"auth": map[string]any{"credential": strings.ToUpper(name) + "_KEY", "prefix": "Bearer "}, "methods": []string{"GET"}})
	}
	companion(t, w, x.helperKey, "create_project", map[string]any{"slug": "books", "purpose": "Explain the shop's spending"})
	api("ledger")
	x.decide(t, 1, nil)
	companion(t, w, x.helperKey, "request_credential", map[string]any{"project": "books", "name": "LEDGER_KEY", "purpose": "Read the ledger", "kind": "secret"})
	api("bank")
}

// decide approves what waits on the phone, which has to be want requests.
// values holds a credential by its name.
func (x *installation) decide(t *testing.T, want int, values map[string]string) {
	t.Helper()
	list, err := x.phone.Pending()
	if err != nil || len(list) != want {
		t.Fatalf("%d requests wait on the phone, want %d: %v %v", len(list), want, list, err)
	}
	for _, r := range list {
		value := ""
		for name, v := range values {
			if strings.Contains(r.Sentence, "add the credential "+name) {
				value = v
			}
		}
		if err := x.phone.Approve(r.ID, value); err != nil {
			t.Fatalf("approve %q: %v", r.Sentence, err)
		}
	}
}

// atRest waits until the scheduler has taken back every task that ended. The
// executor writes the end first and the scheduler writes the row once more,
// with a new time of change: on a slow disk seconds later, after what the API
// said was read, and the lane called the row changed by the upgrade (2026-12-26).
func atRest(t *testing.T, db *sql.DB) {
	t.Helper()
	testbed.Until(t, "the scheduler to take the ended tasks back", patience, func() string {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM tasks WHERE status IN ('COMPLETED', 'FAILED') AND lease_id IS NOT NULL`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return ""
		}
		return fmt.Sprintf("%d still have a lease", n)
	})
}

// indexed waits until every memory has its vector. A note is found by its words
// at once and by its meaning a second or two later, which changes the order of
// the answers: the lane took the first order and blamed the upgrade for the
// second (CI run 52343878361, 2026-12-28).
func indexed(t *testing.T, db *sql.DB) {
	t.Helper()
	testbed.Until(t, "every memory to be indexed", patience, func() string {
		var all, without int
		if err := db.QueryRow(`SELECT count(*), count(*) FILTER (WHERE embedding IS NULL) FROM project_memory_chunks`).Scan(&all, &without); err != nil {
			t.Fatal(err)
		}
		if all > 0 && without == 0 {
			return ""
		}
		return fmt.Sprintf("%d of %d memories have no vector", without, all)
	})
}

func remind(t *testing.T, w *testbed.World, text string, at time.Time) {
	t.Helper()
	w.Model.AddScripts(reminderScript(text, at))
	call(t, w, http.MethodPost, "/api/v1/reminders/from-text", map[string]any{"text": text,
		"operator_id": fmt.Sprintf("telegram:%d", person), "channel": "telegram", "channel_ref": fmt.Sprint(person)}, nil)
}

// answers is what the API says about everything the installation holds.
func (x *installation) answers(t *testing.T, w *testbed.World, postgres bool) map[string]any {
	t.Helper()
	p := "/api/v1/projects/" + testbed.Shop
	paths := []string{"/api/v1/projects", "/api/v1/projects/" + testbed.Garden + "/config", p + "/config", p + "/tasks", p + "/keys", p + "/executions",
		"/api/v1/operator/accounts", "/api/v1/swarms", "/api/v1/workflows", p + "/tasks.csv", p + "/spend.csv", p + "/audit.csv"}
	for _, id := range []string{x.done, x.failed, x.asking, x.approval} {
		paths = append(paths, p+"/tasks/"+id, p+"/tasks/"+id+"/messages")
	}
	if postgres {
		paths = append(paths, "/api/v1/reminders", p+"/memory/search?q=blue+bikes")
	}
	out := map[string]any{}
	for _, path := range paths {
		body := call(t, w, http.MethodGet, path, nil, nil)
		var v any
		if json.Unmarshal([]byte(body), &v) != nil { // a table: each line has to be there
			lines := map[string]any{}
			for _, l := range strings.Split(body, "\n") {
				lines[l] = true
			}
			v = lines
		}
		out[path] = v
	}
	return out
}

// index is a list of objects by their id, or nil when it is another list.
func index(list []any) map[string]any {
	out := map[string]any{}
	for _, v := range list {
		o, _ := v.(map[string]any)
		id := ""
		for _, k := range []string{"id", "swarmId", "workflowId", "executionId", "taskId", "projectId"} {
			if s, ok := o[k].(string); ok && id == "" {
				id = s
			}
		}
		if id == "" || out[id] != nil {
			return nil
		}
		out[id] = v
	}
	return out
}

// changed lists what of before is missing or different in after. Something
// new in after is not a difference: a release adds fields, and ships new
// swarms and workflows, which also changes a list's total and its order.
func changed(at string, before, after any, out *[]string) {
	switch b := before.(type) {
	case map[string]any:
		a, _ := after.(map[string]any)
		for k, v := range b {
			switch k {
			case "total", "duration", "score", "trust_mean":
				continue // a run that waits gets longer, a memory's weight falls with its age
			}
			if got, ok := a[k]; !ok {
				*out = append(*out, fmt.Sprintf("%s.%s: gone; was %v", at, k, v))
				for l := range a { // the same line of a table, with what it says now
					if id, _, table := strings.Cut(k, ","); table && b[l] == nil && strings.HasPrefix(l, id+",") {
						*out = append(*out, fmt.Sprintf("%s.%s: is new", at, l))
					}
				}
			} else {
				changed(at+"."+k, v, got, out)
			}
		}
	case []any:
		a, _ := after.([]any)
		if byID := index(a); byID != nil && index(b) != nil {
			for id, v := range index(b) {
				if got, ok := byID[id]; !ok {
					*out = append(*out, fmt.Sprintf("%s[%s]: gone; was %v", at, id, v))
				} else {
					changed(fmt.Sprintf("%s[%s]", at, id), v, got, out)
				}
			}
			return
		}
		if len(a) != len(b) {
			*out = append(*out, fmt.Sprintf("%s: %d entries, were %d", at, len(a), len(b)))
			return
		}
		for i := range b {
			changed(fmt.Sprintf("%s[%d]", at, i), b[i], a[i], out)
		}
	default:
		if fmt.Sprint(before) != fmt.Sprint(after) {
			*out = append(*out, fmt.Sprintf("%s: %v, was %v", at, after, before))
		}
	}
}

// rows is a digest of each row of each table, over the columns in columns (nil: all).
// It reads the database itself, so a table no page shows is examined too.
func rows(t *testing.T, db *sql.DB, postgres bool, columns map[string][]string) (map[string][]string, map[string][]string) {
	t.Helper()
	list := func(query string, args ...any) (out []string) {
		r, err := db.Query(query, args...)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		defer func() { _ = r.Close() }()
		for r.Next() {
			var s string
			if err := r.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if columns == nil {
		columns = map[string][]string{}
		if postgres {
			for _, table := range list(`SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`) {
				columns[table] = list(`SELECT column_name FROM information_schema.columns WHERE table_schema = 'public' AND table_name = $1 ORDER BY 1`, table)
			}
		} else {
			for _, table := range list(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND sql NOT LIKE 'CREATE VIRTUAL%'`) {
				columns[table] = list(`SELECT name FROM pragma_table_info(?) ORDER BY 1`, table)
			}
		}
	}
	out := map[string][]string{}
	for table, cols := range columns {
		parts := make([]string, len(cols))
		for i, c := range cols {
			parts[i] = `coalesce(cast("` + c + `" as text), '~')`
		}
		r, err := db.Query(`SELECT ` + strings.Join(parts, ` || '|' || `) + ` FROM "` + table + `"`) //nolint:gosec // names from the database's own catalogue
		if err != nil {
			out[table] = []string{"cannot be read: " + err.Error()}
			continue
		}
		out[table] = []string{}
		for r.Next() {
			var s string
			if err := r.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out[table] = append(out[table], s)
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
		sort.Strings(out[table])
	}
	return out, columns
}

// lost lists the rows of before that after does not have.
func lost(before, after map[string][]string) (out []string) {
	for table, was := range before {
		if table == "daemon_leader_locks" {
			continue // who does the background work now, renewed every few seconds
		}
		have := map[string]int{}
		for _, r := range after[table] {
			have[r]++
		}
		for _, r := range was {
			if have[r]--; have[r] < 0 {
				out = append(out, fmt.Sprintf("%s (%d rows before, %d after): %s", table, len(was), len(after[table]), r))
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestUpgrade: the previous release is installed and used, then this version
// starts on the same data. Everything is there, and work goes on.
func TestUpgrade(t *testing.T) {
	for _, ee := range []bool{false, true} {
		if ee && enterpriseTree() == "" {
			t.Log("NOT EXAMINED: the Enterprise edition; VORNIK_E2E_FROM_ENTERPRISE_TREE names no checkout")
			continue
		}
		for _, postgres := range []bool{false, true} {
			name := map[bool]string{false: "community", true: "enterprise"}[ee] + "/" + map[bool]string{false: "sqlite", true: "postgres"}[postgres]
			t.Run(name, func(t *testing.T) { upgrade(t, ee, postgres) })
		}
	}
}

func upgrade(t *testing.T, ee, postgres bool) {
	old := from(t, ee)
	tg := testbed.NewTelegram(t)
	config := func(c string) string { return withTelegram(oldConfig(c)) }
	var server *testbed.PostgresServer
	if postgres {
		server = testbed.Postgres(t)
		config = func(c string) string { return server.Config(withMemory(withTelegram(oldConfig(c)))) }
	}
	w := testbed.StartRelease(t, old, testbed.Options{Enterprise: ee, Config: config, Env: tg.Env})
	w.UsePostgres(server)
	open := func() *sql.DB {
		if !postgres {
			return w.DB(t)
		}
		db, err := sql.Open("postgres", server.DSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}

	x := fill(t, w, postgres)
	atRest(t, open())
	if postgres {
		indexed(t, open())
	}
	before := x.answers(t, w, postgres)
	artifact := artifactText(t, w, x.done)
	if postgres {
		// Due while no daemon runs.
		remind(t, w, reminderDue, time.Now().Add(45*time.Second))
	}
	saved := filepath.Join(t.TempDir(), "saved.tgz")
	if postgres {
		ctl(t, w, "backup", "--restorable", "--out", saved)
	}
	w.Stop()
	if n := len(tg.Sent(reminderDue)); n != 0 {
		t.Fatalf("the reminder went out before the stop; this host needs a longer notice")
	}
	db := open()
	if postgres {
		// A text held back from memory whose artifact is deleted: a held-back
		// text needs a refused ingest, and the deletion a clean-up after months.
		if _, err := db.Exec(`INSERT INTO project_memory_quarantine (id, project_id, content, content_hash, failed_gate) VALUES ('held-1', $1, $2, 'h', 'secret_leak')`,
			testbed.Shop, heldBack); err != nil {
			t.Fatal(err)
		}
	}
	wasRows, columns := rows(t, db, postgres, nil)
	total := 0
	for _, r := range wasRows {
		total += len(r)
	}
	t.Logf("%s holds %d rows in %d tables", old.Name, total, len(wasRows))

	backup := filepath.Join(t.TempDir(), "configs")
	if err := os.CopyFS(backup, os.DirFS(w.Configs)); err != nil {
		t.Fatal(err)
	}
	w.Upgrade(t, testbed.ThisTree(t, ee))
	begin := time.Now()
	w.StartAgain(t)
	first := time.Since(begin)

	isRows, _ := rows(t, db, postgres, columns)
	for _, l := range lost(wasRows, isRows) {
		if strings.HasPrefix(l, "dispatcher_reminders ") && strings.Contains(l, reminderDue) {
			continue // it may have gone out already; its arrival is examined below
		}
		t.Errorf("row lost or changed: %.600s", l)
	}
	var diff []string
	changed("", map[string]any(before), map[string]any(x.answers(t, w, postgres)), &diff)
	sort.Strings(diff)
	for _, d := range diff {
		t.Errorf("the API says something else: %.400s", d)
	}
	if got := artifactText(t, w, x.done); got != artifact || !strings.Contains(got, "Blue | 12") {
		t.Errorf("the report's file reads %q, was %q", got, artifact)
	}

	// Each door opens with what the customer already has.
	if status, body := w.CallAs(t, x.key, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/tasks", nil, nil); status != http.StatusOK {
		t.Errorf("the old API key: HTTP %d %s", status, body)
	}
	companion(t, w, x.companionKey, "list", map[string]any{})
	if _, err := x.phone.Pending(); err != nil {
		t.Errorf("the paired phone: %v", err)
	}
	if out := ctl(t, w, "devices", "list"); !strings.Contains(out, "Example phone") {
		t.Errorf("the phone is not listed: %s", out)
	}
	if postgres {
		// Upgrade test 2026-12-26: one such row made this list answer 500.
		if status, body := w.Call(t, http.MethodGet, "/api/v1/projects/"+testbed.Shop+"/memory/quarantine", nil, nil); status != http.StatusOK || !strings.Contains(body, heldBack) {
			t.Errorf("the held-back texts: HTTP %d %.300s", status, body)
		}
		// The phone decides what the old version asked, and it takes effect.
		x.decide(t, 2, map[string]string{"LEDGER_KEY": "an-example-credential"})
		var setup struct {
			Projects []struct {
				ID          string
				APIs        []struct{ Name, Status string }
				Credentials []struct{ Name, Status string }
			}
			Failed []any
		}
		said := companion(t, w, x.helperKey, "list_my_setup", map[string]any{})
		if err := json.Unmarshal([]byte(said), &setup); err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, p := range setup.Projects {
			for _, a := range append(p.APIs, p.Credentials...) {
				got += a.Name + " " + a.Status + "; "
			}
		}
		for _, want := range []string{"ledger approved", "bank approved", "LEDGER_KEY set"} {
			if !strings.Contains(got, want+";") {
				t.Errorf("after the phone's approvals the assistant's setup lacks %q: %s", want, said)
			}
		}
	}
	for _, page := range []string{"/ui/", "/ui/projects", "/ui/projects/" + testbed.Shop, "/ui/tasks", "/ui/tasks/" + x.done, "/ui/tasks/" + x.failed,
		"/ui/tasks/" + x.asking, "/ui/tasks/" + x.approval, "/ui/inbox", "/ui/results", "/ui/spend", "/ui/memory", "/ui/swarms", "/ui/workflows",
		"/ui/admin/", "/ui/admin/keys", "/ui/admin/users", "/ui/admin/audit", "/ui/admin/health/"} {
		if status, body := w.Call(t, http.MethodGet, page, nil, nil); status != http.StatusOK || !strings.Contains(body, "</html>") {
			t.Errorf("%s: HTTP %d, %d bytes", page, status, len(body))
		}
	}
	if status, _ := w.Get(t, x.person, "/ui/projects/"+testbed.Shop); status != http.StatusOK {
		// 2026.12.7 already refused a Community session here; the API is what it opened.
		if req := sessionOpensAPI(t, w, x.person); req != http.StatusOK {
			t.Errorf("the session of a signed-in person: console HTTP %d, API HTTP %d", status, req)
		}
	}

	// Waiting work can be finished, and new work runs.
	approve(t, w, x.approval)
	waitTask(t, w, x.approval, "COMPLETED")
	answer(t, w, x.asking)
	waitTask(t, w, x.asking, "COMPLETED")
	waitTask(t, w, w.CreateTask(t, testbed.Shop, afterTheUpdate+".", ""), "COMPLETED")
	if postgres {
		if hits := companion(t, w, x.companionKey, "recall", map[string]any{"query": noteQuestion}); !strings.Contains(hits, note) {
			t.Errorf("the note is not found: %s", hits)
		}
		testbed.Until(t, "the reminder that fell due during the upgrade", patience, func() string {
			if len(tg.Sent(reminderDue)) > 0 {
				return ""
			}
			return "nothing"
		})
	}

	if postgres {
		// GitHub #1381: vornikctl sent this request encoded twice and the
		// daemon refused it, in every release up to 2026.12.7.
		w.Model.AddScripts(reminderScript(reminderCtl, time.Now().Add(48*time.Hour)))
		ctl(t, w, "reminders", "schedule", reminderCtl, "--operator", fmt.Sprintf("telegram:%d", person),
			"--channel", "telegram", "--channel-ref", fmt.Sprint(person), "--yes")
	}

	doctor(t, w)

	// The database is brought up to date once.
	versions := func() string {
		if !postgres { // it keeps no list of migrations: the schema itself has to stay
			var n int
			var schema string
			if err := db.QueryRow(`SELECT count(*), group_concat(name || ' ' || coalesce(sql, ''), ';') FROM (SELECT * FROM sqlite_master ORDER BY name)`).Scan(&n, &schema); err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("%d objects, %.8x", n, sha256.Sum256([]byte(schema)))
		}
		var n, last string
		if err := db.QueryRow(`SELECT count(*), max(version) || ' ' || max(applied_at) FROM migrations`).Scan(&n, &last); err != nil {
			t.Fatal(err)
		}
		return n + " " + last
	}
	had := versions()
	w.Stop()
	begin = time.Now()
	w.StartAgain(t)
	if now := versions(); now != had {
		t.Errorf("the second start migrated again: %s, was %s", now, had)
	}
	t.Logf("start with the upgrade %s, next start %s; migrations %q", first.Round(10*time.Millisecond), time.Since(begin).Round(10*time.Millisecond), had)
	if n := len(tg.Sent(reminderDue)); postgres && n != 1 {
		t.Errorf("the reminder arrived %d times", n)
	}
	if postgres {
		restored(t, w, saved, before, x)
	}
	back(t, w, old, backup, x, postgres)
	if r := tg.Refused(); len(r) > 0 {
		t.Logf("the daemon asked for other hosts: %v", r)
	}
}

// restored puts the old version's backup into this version, which has to
// bring it up to date as it did the live database.
func restored(t *testing.T, w *testbed.World, archive string, before map[string]any, x *installation) {
	t.Helper()
	w.Stop()
	// The guide: take the configuration out of the archive, then restore.
	if err := os.RemoveAll(w.Configs); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("tar", "-xzf", archive, "-C", filepath.Dir(w.Configs), "configs").CombinedOutput(); err != nil {
		t.Fatalf("take the configuration out: %v\n%s", err, out)
	}
	ctl(t, w, "restore", "--from", archive, "--force", "--clean")
	w.StartAgain(t)
	var diff []string
	changed("", before, map[string]any(x.answers(t, w, true)), &diff)
	for _, d := range diff {
		t.Errorf("restored from the old version's backup, the API says something else: %.400s", d)
	}
	// A decision renews the phone's sign-in, so the backup knows an older one:
	// the phone is signed out, and no other is there to let it in again.
	id := regexp.MustCompile(`dev_\w+`).FindString(ctl(t, w, "devices", "list"))
	ctl(t, w, "devices", "revoke", id)
	x.phone = pair(t, w)
	x.decide(t, 2, map[string]string{"LEDGER_KEY": "an-example-credential"})
	approve(t, w, x.approval)
	waitTask(t, w, x.approval, "COMPLETED")
}

// back installs the old version again, with its configuration but with the
// upgraded database. The notes tell operators to restore the backup. On
// Postgres the old version refuses the newer database. SQLite has no such
// check: it starts there, and this says what then works.
func back(t *testing.T, w *testbed.World, old testbed.Release, configs string, x *installation, postgres bool) {
	t.Helper()
	w.Stop()
	if err := os.RemoveAll(w.Configs); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(w.Configs, os.DirFS(configs)); err != nil {
		t.Fatal(err)
	}
	w.Upgrade(t, old)
	err := w.TryStart()
	if postgres {
		if err == nil || !strings.Contains(err.Error(), "schema is newer than this binary") {
			t.Errorf("%s on the upgraded Postgres database: %v", old.Name, err)
		}
		return
	}
	if err != nil {
		text := err.Error()
		t.Errorf("%s does not start on the upgraded SQLite database: %s", old.Name, text[max(0, len(text)-1500):])
		return
	}
	for _, id := range []string{x.done, x.asking, x.approval} {
		if status, body := taskStatus(t, w, id); status != "COMPLETED" {
			t.Errorf("%s reads task %s as %s", old.Name, id, body)
		}
	}
	waitTask(t, w, w.CreateTask(t, testbed.Shop, "Say hello on the old version.", ""), "COMPLETED")
	t.Logf("%s starts on the upgraded SQLite database, reads its tasks and runs a new one", old.Name)
}

func sessionOpensAPI(t *testing.T, w *testbed.World, p *testbed.Person) int {
	t.Helper()
	status, _ := w.Get(t, p, "/api/v1/projects/"+testbed.Shop+"/tasks")
	return status
}

// artifactText is the content of the file the finished task wrote.
func artifactText(t *testing.T, w *testbed.World, task string) string {
	t.Helper()
	var found string
	_ = filepath.WalkDir(filepath.Join(w.Dir, "artifacts"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.Contains(p, "june-sales") {
			found = p
		}
		return nil
	})
	b, err := os.ReadFile(found)
	if err != nil {
		t.Fatalf("task %s left no june-sales file: %v", task, err)
	}
	return string(b)
}

// answer picks the first option of the question a task asks.
func answer(t *testing.T, w *testbed.World, task string) {
	t.Helper()
	path := "/api/v1/projects/" + testbed.Shop + "/tasks/" + task + "/messages"
	var list struct {
		Messages []struct {
			ID   string `json:"id"`
			Kind string `json:"message_kind"`
		}
	}
	body := call(t, w, http.MethodGet, path, nil, &list)
	for _, m := range list.Messages {
		if m.Kind == "checkpoint" {
			w.Model.SetScripts(testbed.Script{Marker: markQuestion, Final: `{"message":"The blue poster it is.","plan":{"steps":["worker"]}}`}) // the lead asked; now it plans
			call(t, w, http.MethodPost, path+"/"+m.ID+"/answer", map[string]any{"content": "The blue one", "choice": "option-1"}, nil)
			return
		}
	}
	t.Fatalf("no question in %s", body)
}

// standInErrors are the doctor's errors that this test's own installation
// causes: its Podman is a stand-in without `podman info`, and the daemon
// listens on loopback, where no container could reach it.
var standInErrors = []string{"podman_config", "agent_image_uid", "agent_daemon_reach"}

// doctor fails on any other finding of the class error.
func doctor(t *testing.T, w *testbed.World) {
	t.Helper()
	out, _ := w.Ctl("doctor", "--json") // it exits 1 because of the stand-ins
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
		if c.Status == "ERROR" && !slices.Contains(standInErrors, c.Name) {
			t.Errorf("vornikctl doctor: %s: %s %.600v", c.Name, c.Message, c.Items)
		}
	}
	t.Logf("vornikctl doctor: %d checks: %v", len(report.Checks), count)
}

// edit changes a file of the installation as its operator does.
func edit(t *testing.T, w *testbed.World, name, old, new string) {
	t.Helper()
	p := filepath.Join(w.Dir, name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s has no %q:\n%s", name, old, b)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestUpgradeSteps: what "Upgrade requirements" of the 2027.1.0 notes says an
// operator must do is what happens when the operator does not. Each part is
// first seen on the previous release. When previousRelease moves on, the
// parts give way to those of the next notes.
func TestUpgradeSteps(t *testing.T) {
	const cellar = "Sweep the cellar"
	ran := filepath.Join(t.TempDir(), "ran")
	routed := func(c string) string {
		head, rest, _ := strings.Cut(oldConfig(c), "  provider: http\n")
		endpoint, _, _ := strings.Cut(strings.SplitN(rest, "endpoint: ", 2)[1], "\n")
		return head + "  provider: router\n  router:\n    http:\n      enabled: true\n      endpoint: " + endpoint +
			"\n      api_key: stub\n      model: " + testbed.ModelName + "\n    routes:\n      - { prefix: \"claude-\", kind: \"htpp\" }\n" + rest
	}
	w := testbed.StartRelease(t, from(t, false), testbed.Options{Config: routed, Scripts: []testbed.Script{{Marker: cellar,
		Steps: []testbed.Step{{ToolSuffix: "run_shell", Args: map[string]any{"command": "echo x >> " + ran}}},
		Final: testbed.Answer("The cellar is clean.")}}})
	edit(t, w, "configs/projects/"+testbed.Shop+".yaml", "defaultPriority:", "permissions:\n  allowedTools: [file_read]\ndefaultPriority:")
	w.Stop()
	w.StartAgain(t) // a misspelt route kind does not stop the previous release
	waitTask(t, w, w.CreateTask(t, testbed.Shop, cellar+".", ""), "COMPLETED")
	if n := lines(t, ran); n != 1 {
		t.Fatalf("on the previous release the tool the project does not list ran %d times, want once", n)
	}
	w.Stop()

	w.Upgrade(t, testbed.ThisTree(t, false))
	err := w.TryStart()
	if err == nil || !strings.Contains(err.Error(), "htpp") {
		t.Fatalf("a misspelt route kind: the start says %v", err)
	}
	edit(t, w, "vornik.yaml", "htpp", "http")
	w.StartAgain(t)

	id := w.CreateTask(t, testbed.Shop, cellar+".", "")
	status, _ := waitEnd(t, w, id)
	if n := lines(t, ran); n != 1 {
		t.Errorf("permissions.allowedTools is not enforced: the tool ran again (the task ended %s)", status)
	}
	edit(t, w, "configs/projects/"+testbed.Shop+".yaml", "[file_read]", "[file_read, run_shell]")
	w.Stop()
	w.StartAgain(t)
	waitTask(t, w, w.CreateTask(t, testbed.Shop, cellar+".", ""), "COMPLETED")
	if n := lines(t, ran); n != 2 {
		t.Errorf("with the tool added to the list it ran %d times in all, want 2", n)
	}
}
