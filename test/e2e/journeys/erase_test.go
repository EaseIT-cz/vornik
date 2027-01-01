//go:build e2e_journeys

package journeys

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/test/e2e/testbed"
)

type erasePerson struct {
	first, last, email, mark string
	note                     string // what the person has the assistant remember
	telegram                 int64
	account, keyID, key      string
	session                  *testbed.Person
	task, mission            string
}

func (p *erasePerson) name() string { return p.first + " " + p.last }

func eraseConfig(server *testbed.PostgresServer, people ...*erasePerson) func(string) string {
	return func(c string) string {
		c = strings.Replace(c, "level: debug", "level: info", 1)
		users := ""
		for _, p := range people {
			users += fmt.Sprintf("    \"%d\": [%s]\n", p.telegram, testbed.Shop)
		}
		c = strings.Replace(c, "telegram:\n  enabled: false\n", "telegram:\n  enabled: true\n  bot_token: \"1:e2e\"\n"+
			"  session_path: \"data/telegram/sessions.json\"\n  allowed_users:\n"+users, 1)
		if server == nil {
			return c
		}
		_, rest, _ := strings.Cut(c, "chat:\n")
		_, rest, _ = strings.Cut(rest, "endpoint: ")
		endpoint, _, _ := strings.Cut(rest, "\n")
		head, tail, _ := strings.Cut(c, "memory:\n")
		_, tail, _ = strings.Cut(tail, "\n")
		return server.Config(head + "memory:\n  enabled: true\n  embedding_endpoint: " + endpoint + `
  embedding_model: "e2e-embed"
  embedding_dimension: 1024
  embedding_cache_enabled: true
  response_cache_enabled: true
  consolidate_interval_seconds: 5
  graph:
    enabled: true
    extractor_model: ` + testbed.ModelName + `
    resolver_model: ` + testbed.ModelName + `
    relationship_model: ` + testbed.ModelName + `
    validator_model: ` + testbed.ModelName + `
    poll_interval_seconds: 1
` + tail)
	}
}

// eraseEnrol makes an administrator: only they start missions.
func eraseEnrol(t *testing.T, w *testbed.World, p *erasePerson) {
	var made struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	call(t, w, "POST", "/api/v1/operator/accounts", map[string]any{"displayName": p.name(), "role": testbed.Administrator, "projects": []string{testbed.Shop}}, &made)
	p.account = made.Account.ID
	p.keyID, p.key = w.CreateKey(t, testbed.Shop, p.first+"'s laptop")
	call(t, w, "POST", "/api/v1/operator/accounts/"+p.account+"/assign-key", map[string]string{"keyId": p.keyID}, nil)
	p.session = &testbed.Person{AccountID: p.account, Role: testbed.Administrator, Cookies: w.Exchange(t, p.key)}
}

func eraseAs(t *testing.T, w *testbed.World, p *erasePerson, method, path string, in, out any) string {
	t.Helper()
	status, body := w.CallAs(t, p.key, method, path, in, out)
	if status >= 300 {
		t.Fatalf("%s %s as %s: HTTP %d: %s", method, path, p.first, status, body)
	}
	return body
}

func eraseChat(t *testing.T, w *testbed.World, p *erasePerson, text, answer string) {
	t.Helper()
	path := "/ui/projects/" + testbed.Shop + "/chat"
	if len(p.session.Cookies) > 0 && !eraseHasCookie(p, "vornik_chat_session") {
		req, _ := http.NewRequest("GET", w.URL+path, nil)
		for _, c := range p.session.Cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		p.session.Cookies = append(p.session.Cookies, resp.Cookies()...)
	}
	var status int
	var body string
	testbed.Until(t, "the end of the turn before", patience, func() string { // its answer shows a moment earlier
		if status, body = w.Post(t, p.session, path+"/turns", url.Values{"prompt": {text}}); status == http.StatusConflict {
			return body
		}
		return ""
	})
	var turn struct{ Turn string }
	if status != http.StatusAccepted || json.Unmarshal([]byte(body), &turn) != nil {
		t.Fatalf("chat: HTTP %d %s", status, body)
	}
	testbed.Until(t, "the answer in the console", patience, func() string {
		_, body := w.Get(t, p.session, path+"/turns/"+turn.Turn)
		if strings.Contains(body, answer) {
			return ""
		}
		return body
	})
}

func eraseHasCookie(p *erasePerson, name string) bool {
	for _, c := range p.session.Cookies {
		if c.Name == name {
			return true
		}
	}
	return false
}

// eraseTask runs a task over a file, and returns its id.
func eraseTask(t *testing.T, w *testbed.World, p *erasePerson) string {
	t.Helper()
	var made struct{ TaskID string }
	eraseAs(t, w, p, "POST", "/api/v1/projects/"+testbed.Shop+"/tasks", map[string]any{"taskType": "request",
		"context": map[string]string{"prompt": "Write my report, " + p.mark + "task."},
		"inputArtifacts": []map[string]string{{"name": p.mark + "input.md",
			"content": base64.StdEncoding.EncodeToString([]byte(p.name() + " lives at " + p.mark + "address, " + p.email))}}}, &made)
	testbed.Until(t, "the task", patience, func() string {
		s, body := taskStatus(t, w, made.TaskID)
		if s == "COMPLETED" {
			return ""
		}
		return body
	})
	return made.TaskID
}

func eraseSay(t *testing.T, tg *testbed.Telegram, p *erasePerson, text, answer string) {
	t.Helper()
	tg.Say(p.telegram, text)
	testbed.Until(t, "the answer on Telegram", patience, func() string {
		for _, m := range tg.Sent(answer) {
			if m.Chat == p.telegram {
				return ""
			}
		}
		return fmt.Sprint(tg.Sent(""))
	})
}

func eraseCtl(t *testing.T, w *testbed.World, args ...string) string {
	t.Helper()
	out, err := w.Ctl(args...)
	if err != nil {
		t.Fatalf("vornikctl %v: %v\n%s", args, err, out)
	}
	return out
}

const eraseMissions = "/api/v1/projects/" + testbed.Shop + "/missions"

// use is one person's day.
func (p *erasePerson) use(t *testing.T, w *testbed.World, tg *testbed.Telegram, postgres bool) {
	m := p.mark
	w.Model.AddScripts(
		testbed.Script{Marker: m + "console", Final: "The keys hang by the door, " + m + "consoleanswer."},
		testbed.Script{Marker: m + "task", Steps: []testbed.Step{{ToolSuffix: "file_write", Args: map[string]any{
			"path": "artifacts/out/" + m + "report.md", "content": "Report for " + p.name() + ": " + m + "result\n"}}},
			Final: testbed.Answer("Written for " + p.name() + ", " + m + "answer.")},
		testbed.Script{Marker: m + "mission", Final: "Noted, " + m + "missionanswer."},
		testbed.Script{Marker: m + "proxy", Final: "Yes, " + m + "proxyanswer."},
		testbed.Script{Marker: "CHUNK:\\n" + p.name(), Final: fmt.Sprintf(`[{"type":"PERSON","name":%q,"char_start":0,"char_end":%d,"surface":%q}]`, p.name(), len(p.name()), p.name())},
	)
	eraseChat(t, w, p, "I am "+p.name()+", where are my keys? "+m+"console", m+"consoleanswer")

	p.task = eraseTask(t, w, p)

	if status, body := w.Post(t, p.session, "/ui/missions/new", url.Values{"project": {testbed.Shop}, "from": {"own"}, "do": {"start"},
		"charter": {"Look after my balcony, " + m + "mission. I am " + p.name()}}); status != http.StatusSeeOther {
		t.Fatalf("start a mission as %s: HTTP %d %s", p.first, status, body)
	}
	var list struct {
		Missions []struct{ ID, Charter string }
	}
	call(t, w, "GET", eraseMissions, nil, &list)
	for _, x := range list.Missions {
		if strings.Contains(x.Charter, m) {
			p.mission = x.ID
		}
	}
	w.WaitMission(t, testbed.Shop, p.mission, func(x testbed.Mission) bool { return x.Turn > 0 && !x.Running })

	eraseAs(t, w, p, "POST", "/v1/chat/completions", map[string]any{"model": testbed.ModelName,
		"messages": []map[string]string{{"role": "user", "content": "Is it warm? " + m + "proxy"}}}, nil)

	var code struct{ Code string }
	call(t, w, "POST", "/api/v1/operator/accounts/"+p.account+"/link-code", map[string]any{}, &code)
	tg.Say(p.telegram, "/link "+code.Code)
	time.Sleep(2 * time.Second)
	eraseSay(t, tg, p, "/project "+testbed.Shop, testbed.Shop)
	steps := []testbed.Step{{ToolSuffix: "update_operator_profile", Args: map[string]any{"key": "notes", "value": p.name() + " likes " + m + "profile", "rationale": "said so " + m + "rationale"}}}
	if postgres {
		steps = append(steps,
			testbed.Step{ToolSuffix: "remember", Args: map[string]any{"content": p.note, "scope": "personal"}},
			testbed.Step{ToolSuffix: "set_reminder", Args: map[string]any{"content": "Buy " + m + "reminder", "fire_in_seconds": 864000}})
	}
	w.Model.AddScripts(testbed.Script{Marker: m + "telegram", Steps: steps, Final: "All kept, " + m + "telegramanswer."})
	eraseSay(t, tg, p, "Remember about me: "+m+"telegram", m+"telegramanswer")
}

// plant stores what the bed has no way to make, as the product writes it (GitHub
// #1430): places that no list and no report named.
func (p *erasePerson) plant(t *testing.T, db *sql.DB) {
	t.Helper()
	speaker, says := fmt.Sprintf("telegram:%d", p.telegram), fmt.Sprintf(`{"text": "%s asks for %splan"}`, p.name(), p.mark)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO chat_memory_write_confirmations (channel, session_id, content_fingerprint, scope, operator_id, expires_at)
			VALUES ('telegram', $1, 'f', 'shared', $2, NOW() + INTERVAL '15 minutes')`, []any{fmt.Sprint(p.telegram), speaker}},
		{`INSERT INTO chat_memory_write_audit (channel, session_id, content_fingerprint, scope, operator_id, proposed_at, acknowledged_at)
			VALUES ('telegram', $1, 'f', 'shared', $2, NOW(), NOW())`, []any{fmt.Sprint(p.telegram), speaker}},
		{`INSERT INTO project_wizard_sessions (id, operator_id, transcript) VALUES ($1, $2, $3::jsonb)`, []any{"pw-" + p.mark, "api_key_id:" + p.keyID, says}},
		{`INSERT INTO fixit_sessions (id, operator_id, failure_kind, failure_ref_id, transcript) VALUES (md5($1), 'local:dev', 'task', 'x', $2::jsonb)`, []any{p.mark, says}},
		{`INSERT INTO project_memory_quarantine (id, project_id, content, content_hash, failed_gate) VALUES (md5($1), $2, $1, 'h', 'min_content')`,
			[]any{p.name() + " asks for " + p.mark + "plan", testbed.Shop}},
		{`INSERT INTO approver_devices (id, label, token_hash, paired_at, paired_by, last_used_at) VALUES (md5($1), $1, md5($1), NOW(), 'first-device', NOW())`, []any{p.name() + "'s phone"}},
		{`INSERT INTO project_skills (id, project_id, name, description, body, body_sha256, author, proposed_at) VALUES (md5($1), $2, md5($1), 'd', 'b', 'x', $1, NOW())`, []any{p.name(), testbed.Shop}},
		{`INSERT INTO cross_project_calls (id, caller_task_id, caller_step_id, caller_project, callee_project, callee_workflow, payload, expected_schema, status)
			VALUES (md5($1), $1, 's', $2, 'other', 'w', $3::jsonb, 'x', 'completed')`, []any{p.task, testbed.Shop, says}},
		{`INSERT INTO project_spawns (id, parent_task_id, parent_project, parent_step_id, spawned_project, template_slug, params)
			VALUES (md5($1), $1, $2, 's', md5($1), 't', $3::jsonb)`, []any{p.task, testbed.Shop, says}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// eraseHits is what a search found: the text around each find, by place. A
// place is table.column, or a file with the ids and dates of its path as "*".
type eraseHits map[string][]string

// eraseOnlyMark begins a find that holds the person's mark and nothing else of
// them.
const eraseOnlyMark = "only the mark: "

type eraseExamined struct{ tables, cells, files int }

// needles is everything that points at the person.
func (p *erasePerson) needles() []string {
	// The mark is last: a text found by it names the person in no other way.
	// Postgres keeps word stems in its text index.
	return []string{p.first, p.last, p.last[:len(p.last)-2], p.email, fmt.Sprint(p.telegram), p.account, p.keyID, p.key, p.mark}
}

// eraseSearch looks for the person in each cell of each table and in each
// file: as plain text in any case, as JSON escapes it, and in base64.
func eraseSearch(t *testing.T, w *testbed.World, db *sql.DB, postgres bool, p *erasePerson) (hits eraseHits, seen eraseExamined) {
	t.Helper()
	hits = eraseHits{}
	var plain, coded [][]byte
	for _, n := range p.needles() {
		plain = append(plain, []byte(strings.ToLower(n)))
		if q := strings.Trim(strconv.QuoteToASCII(n), `"`); q != n {
			plain = append(plain, []byte(strings.ToLower(q)))
		}
		for shift := range 3 {
			// The characters whose bits all come from the needle.
			e := base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat(" ", shift) + n))
			if e = e[(shift*8+5)/6 : len(e)-1]; len(e) > 6 {
				coded = append(coded, []byte(e))
			}
		}
	}
	find := func(where string, b []byte) {
		low := bytes.ToLower(b)
		for _, n := range plain {
			if i := bytes.Index(low, n); i >= 0 {
				text := string(low[max(0, i-60):min(len(low), i+80)])
				if string(n) == p.mark {
					text = eraseOnlyMark + text
				}
				hits[where] = append(hits[where], text)
				return
			}
		}
		for _, n := range coded {
			if i := bytes.Index(b, n); i >= 0 {
				hits[where] = append(hits[where], "base64: "+string(b[max(0, i-20):min(len(b), i+40)]))
				return
			}
		}
	}
	ids := regexp.MustCompile(`_?20\d{6}[0-9_a-f]*(-[0-9a-f]{4})?|[0-9a-f-]{32,}`)
	place := func(rel string) string { return ids.ReplaceAllString(rel, "*") }
	list := `SELECT name FROM sqlite_master WHERE type = 'table'`
	if postgres {
		list = `SELECT quote_ident(n.nspname) || '.' || quote_ident(c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind IN ('r', 'm') AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')`
	}
	r, err := db.Query(list)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for r.Next() {
		var n string
		if err := r.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	_ = r.Close()
	sort.Strings(names)
	for _, n := range names {
		r, err := db.Query("SELECT * FROM " + n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		cols, err := r.Columns()
		if err != nil {
			t.Fatal(err)
		}
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for r.Next() {
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				if v == nil {
					continue
				}
				seen.cells++
				b, ok := v.([]byte)
				if !ok {
					b = []byte(fmt.Sprint(v))
				}
				find(strings.TrimPrefix(n, "public.")+"."+cols[i], b)
			}
		}
		if err := r.Err(); err != nil {
			t.Fatal(err)
		}
		_ = r.Close()
		seen.tables++
	}
	err = filepath.WalkDir(w.Dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(w.Dir, p)
		if d.IsDir() {
			return nil
		}
		find("file name "+place(rel), []byte(rel))
		if !d.Type().IsRegular() || strings.HasPrefix(rel, "bin/") || strings.HasPrefix(rel, "path/podman") {
			return nil
		}
		b, err := os.ReadFile(p)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		seen.files++
		find("file "+place(rel), b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hits, seen
}

// eraseShop lets chats write memory.
const eraseShop = `projectId: "bikeshop"
displayName: "Bike shop"
swarmId: "e2e-swarm"
defaultWorkflowId: "e2e-answer"
defaultPriority: 50
maxConcurrentTasks: 2
budget:
  daily_soft_usd: 5
  daily_hard_usd: 50
memory:
  write_channels: [telegram, web]
`

// eraseRows reads one text column.
func eraseRows(t *testing.T, db *sql.DB, q string) (out []string) {
	t.Helper()
	r, err := db.Query(q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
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

func eraseID(t *testing.T, out, prefix string) string {
	t.Helper()
	id := regexp.MustCompile(prefix + `[0-9.]+[0-9]`).FindString(out)
	if id == "" {
		t.Fatalf("no %s in %s", prefix, out)
	}
	return id
}

// eraseRequest opens a request and records that the person was identified.
func eraseRequest(t *testing.T, w *testbed.World, subject string, args ...string) string {
	t.Helper()
	req := eraseID(t, eraseCtl(t, w, append([]string{"subject", "request", subject}, args...)...), "dsr_")
	eraseCtl(t, w, "subject", "verify", req, "--by", "the e2e administrator", "--how", "a signed letter")
	return req
}

func eraseLink(t *testing.T, w *testbed.World, db *sql.DB, subject, table, query string, args ...string) {
	t.Helper()
	rows := eraseRows(t, db, query)
	if len(rows) == 0 {
		t.Errorf("nothing of the person in %s", table)
	}
	for _, r := range rows {
		eraseCtl(t, w, append([]string{"subject", "link", subject, "--table", table, "--row", r, "--project", testbed.Shop}, args...)...)
	}
}

// TestErase is journey 6 of GitHub #1381: two people use Vornik in every way
// the bed has, an administrator exports and erases one of them as the
// documentation says, and every table and every file is then searched for her.
// On SQLite, which exports but does not erase, the refusal changes nothing.
func TestErase(t *testing.T) {
	for _, postgres := range []bool{true, false} {
		t.Run(map[bool]string{true: "postgres", false: "sqlite"}[postgres], func(t *testing.T) { eraseJourney(t, postgres) })
	}
}

func eraseJourney(t *testing.T, postgres bool) {
	a := &erasePerson{first: "Zoë", last: "Quillfeather", email: "zoe.quillfeather@example.com", telegram: 7312904455, mark: "azurite",
		note: "Zoë Quillfeather is allergic to azuritenuts and tells everybody in the shop about it."}
	b := &erasePerson{first: "Bertold", last: "Mossgrave", email: "bertold.mossgrave@example.com", telegram: 6120447381, mark: "beryl",
		note: "Bertold Mossgrave lends his beryltools to Zoë Quillfeather each spring and wants them back by June."}
	tg := testbed.NewTelegram(t)
	var server *testbed.PostgresServer
	if postgres {
		server = testbed.Postgres(t)
	}
	w := testbed.StartRelease(t, testbed.ThisTree(t, false), testbed.Options{Config: eraseConfig(server, a, b), Env: tg.Env,
		Files: map[string]string{"projects/bikeshop.yaml": eraseShop}})
	var db *sql.DB
	if postgres {
		var err error
		if db, err = sql.Open("postgres", server.DSN); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
	} else {
		db = w.DB(t)
	}
	// The graph is unsure, so it sets the entity aside: the search must find it.
	w.Model.AddScripts(testbed.Script{Marker: "CANDIDATES:\\n", Final: `[{"candidate_id":"cand-0","decision":"ambiguous"}]`},
		testbed.Script{Marker: "CHUNK:\\n" + b.note, Final: fmt.Sprintf(`[{"type":"PERSON","name":%q,"surface":%q}]`, a.name(), a.name())},
		testbed.Script{Marker: "Remove this person's personal data",
			Final: "Bertold Mossgrave lends his beryltools to a friend each spring and wants them back by June."})
	for _, p := range []*erasePerson{a, b} {
		tg.Name(p.telegram, p.first, p.last, p.mark+"_rider")
		eraseEnrol(t, w, p)
		p.use(t, w, tg, postgres)
		if postgres {
			p.plant(t, db)
		}
	}
	// She writes in his task (GitHub #1456); her words are nowhere linked.
	eraseAs(t, w, a, "POST", "/api/v1/projects/"+testbed.Shop+"/tasks/"+b.task+"/messages", map[string]any{"kind": "message", "content": "Take the azuritemessage too."}, nil)
	testbed.Until(t, "his task, run again with her message", patience, func() string {
		s, body := taskStatus(t, w, b.task)
		if s == "COMPLETED" {
			return ""
		}
		return body
	})
	// Bertold writes about Zoë, and about somebody who never used Vornik.
	eraseChat(t, w, b, "Ask "+a.name()+" about berylquestion", "berylconsoleanswer")
	eraseChat(t, w, b, "Ask Cyril Hollowbrook about berylsecond", "berylconsoleanswer")
	time.Sleep(8 * time.Second) // the graph and the consolidation run each second and each 5 s

	used, _ := eraseSearch(t, w, db, postgres, a)
	bertold, _ := eraseSearch(t, w, db, postgres, b)
	for _, where := range eraseUsed(postgres) {
		if len(used[where]) == 0 {
			t.Errorf("before the erasure the search does not find her in %s", where)
		}
	}

	// The administrator collects what is hers.
	sub := eraseID(t, eraseCtl(t, w, "subject", "create", "--name", a.name()), "ds_")
	identify := func(kind, value string) {
		out, err := w.Ctl("subject", "identify", sub, "--kind", kind, "--value", value)
		if _, owner, ok := strings.Cut(out, "already belongs to subject "); err != nil && ok {
			sub = strings.TrimRight(strings.Fields(owner)[0], ";")
			t.Logf("%s %s is subject %s", kind, value, sub)
			return
		}
		if err != nil {
			t.Fatalf("identify %s: %v %s", kind, err, out)
		}
	}
	// Her own memory note made a subject of her Telegram account.
	identify("operator_id", fmt.Sprintf("telegram:%d", a.telegram))
	identify("operator_id", "account:"+a.account)
	identify("name", a.name())
	identify("email", a.email)
	identify("user_id", a.account)
	identify("channel", fmt.Sprintf("telegram:%d", a.telegram))
	identify("channel", fmt.Sprint(a.telegram))

	acc := eraseRequest(t, w, sub, "--kind", "access")
	if postgres {
		// What names her: the search on the request's page.
		admin := w.SignIn(t, testbed.Administrator)
		page := "/ui/operator/regulatory/requests/" + acc + "/resolve"
		form := url.Values{"name": {a.name()}, "action": {"search"}}
		_, body := w.Post(t, admin, page, form)
		// Bertold's web chat and his Telegram chat name her too: the page says
		// whose they are.
		for _, whose := range []string{"The web chat of " + b.name() + " (account " + b.account + ")", "This person&#39;s own web chat",
			"The private chat of " + b.name() + " (account " + b.account + ")", "an erasure deletes all of it"} {
			if !strings.Contains(body, whose) {
				t.Errorf("the search does not say %q", whose)
			}
		}
		form.Set("action", "apply")
		for _, m := range regexp.MustCompile(`name="((?:kg|chunk|chat|task|doc|profile|session):[^"]+)" value="(confirm|adopt)"`).FindAllStringSubmatch(body, -1) {
			form.Set(m[1], m[2])
		}
		_, body = w.Post(t, admin, page, form)
		for _, kind := range []string{"kg", "chunk", "chat"} {
			if !regexp.MustCompile(`<li>` + kind + ` [^<]*: ok`).MatchString(body) {
				t.Errorf("the search found no %s that names her: %s", kind, regexp.MustCompile(`<li>[^<]*</li>`).FindAllString(body, -1))
			}
		}
	}
	// What is hers alone.
	like := func(cols ...string) string {
		for i, c := range cols {
			cols[i] = "lower(CAST(" + c + " AS TEXT)) LIKE '%" + a.mark + "%'"
		}
		return strings.Join(cols, " OR ")
	}
	// Her own chats, their stored conversations and the notes about her need no
	// link (GitHub #1484).
	eraseLink(t, w, db, sub, "user_identities", "SELECT id FROM user_identities WHERE user_id = '"+a.account+"'")
	eraseLink(t, w, db, sub, "artifacts", "SELECT id FROM artifacts WHERE task_id = '"+a.task+"' OR name LIKE '%"+fmt.Sprint(a.telegram)+"' OR "+like("name"))
	eraseLink(t, w, db, sub, "extracted_documents", "SELECT id FROM extracted_documents WHERE "+like("metadata_blob"))
	if postgres {
		eraseLink(t, w, db, sub, "project_memory_chunks", "SELECT id FROM project_memory_chunks WHERE content LIKE '%azuritenuts%'")
	}

	file := filepath.Join(t.TempDir(), "export.json")
	eraseCtl(t, w, "subject", "export", acc, "--out", file)
	x, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	eraseCheckExport(t, string(x), a, b, postgres)

	req := eraseRequest(t, w, sub, "--kind", "erasure", "--ground", "art17_1_b_consent_withdrawn")
	var whole eraseRowSet
	if postgres {
		plantBystander(t, db)
		whole = eraseAllRows(t, db)
	}
	out, err := w.Ctl(eraseCommand(req)...)
	if postgres {
		// Her mission runs, so the first erasure leaves it and says what to do.
		if err != nil || !strings.Contains(out, "This erasure is INCOMPLETE") || !strings.Contains(out, "stop it, or edit the charter first") || strings.Contains(out, "request "+req+" actioned") {
			t.Errorf("an erasure with an active mission: %v\n%s", err, out)
		}
		const charter = "SELECT charter FROM missions WHERE charter LIKE '%azuritemission%'"
		if got := eraseRows(t, db, charter); len(got) != 1 || !strings.Contains(got[0], a.name()) {
			t.Errorf("the charter of the active mission reads %q", got)
		}
		call(t, w, "POST", eraseMissions+"/"+a.mission+"/stop", map[string]any{}, nil)
		out, err = w.Ctl(eraseCommand(req)...)
		if got := eraseRows(t, db, charter); len(got) != 1 || !strings.HasSuffix(got[0], "azuritemission. I am [person removed]") {
			t.Errorf("the charter of the stopped mission reads %q", got)
		}
		if got := eraseRows(t, db, "SELECT payload FROM tasks WHERE id = '"+b.task+"'"); len(got) != 1 || !strings.Contains(got[0], "beryltask") {
			t.Errorf("Bertold's task reads %q", got)
		}
	}
	time.Sleep(8 * time.Second)
	left, seen := eraseSearch(t, w, db, postgres, a)
	t.Logf("before: found in %d places; after: in %d; examined %d tables with %d values, and %d files", len(used), len(left), seen.tables, seen.cells, seen.files)
	eraseKept(t, w, db, postgres, b, bertold)
	if !postgres {
		// Documented: only PostgreSQL erases a person (compliance.md, "SQLite installs").
		if err == nil || !strings.Contains(out, "requires database.driver=postgres") {
			t.Errorf("an erasure on SQLite: %v %s", err, out)
		}
		eraseKept(t, w, db, postgres, a, used)
		return
	}
	if err != nil || !strings.Contains(out, "request "+req+" actioned") {
		t.Errorf("the erasure is not complete: %v\n%s", err, out)
	}
	for _, l := range eraseUnexpected(left) {
		t.Error(l)
	}
	for where := range eraseLeft {
		if len(left[where]) == 0 {
			t.Errorf("%s holds nothing of her any more: take it off eraseLeft", where)
		}
	}
	eraseCanFail(t, w, db, a, left)

	const asked = "SELECT user_message FROM chat_audit_log WHERE user_message LIKE '%berylquestion%'"
	if got := eraseRows(t, db, asked); len(got) != 1 || !strings.HasPrefix(got[0], "Ask [person removed] about berylquestion") {
		t.Errorf("Bertold's message about her reads %q", got)
	}
	const chat = "SELECT history FROM channel_sessions WHERE kind = 'webchat' AND CAST(history AS TEXT) LIKE '%beryl%'"
	got := eraseRows(t, db, chat)
	if len(got) != 1 || !strings.Contains(got[0], "Ask [person removed] about berylquestion") || !strings.Contains(got[0], "berylsecond") {
		t.Errorf("Bertold's web chat reads %q", got)
	}
	const telegram = "SELECT history FROM channel_sessions WHERE kind = 'telegram'"
	if got := eraseRows(t, db, telegram); len(got) != 1 || !strings.Contains(got[0], "beryltools to [person removed] each spring") {
		t.Errorf("of the two Telegram chats, his must be left, with her masked: %q", got)
	}
	if !strings.Contains(out, "The web chat of "+b.name()) || !strings.Contains(out, "The private chat of "+b.name()) {
		t.Errorf("the erasure does not say whose conversations it masked:\n%s", out)
	}
	const hers = "SELECT author_id || ': ' || content FROM task_messages WHERE author_id LIKE 'removed-participant-%'"
	if got := eraseRows(t, db, hers); len(got) != 1 || !strings.HasPrefix(got[0], "removed-participant-1: [message removed at the request of a participant on ") {
		t.Errorf("her message in his task reads %q", got)
	}
	eraseOnlyHers(t, whole, eraseAllRows(t, db), append(a.needles(), a.task, a.mission, sub))
	if lost := eraseRows(t, db, `SELECT id FROM chat_audit_log c WHERE COALESCE(system_prompt_hash, '') <> ''
			AND NOT EXISTS (SELECT 1 FROM chat_system_prompts p WHERE p.hash = c.system_prompt_hash)`); len(lost) != 0 {
		t.Errorf("chat turns that are left lost their system prompt: %q", lost)
	}
	eraseByLabel(t, w, db)
	eraseShortNames(t, w, db)
	eraseWipe(t, w, db)
	// And he works on.
	eraseChat(t, w, b, "Is it still there? berylconsole", "berylconsoleanswer")
	eraseTask(t, w, b)
	if f := w.Model.Failures(); len(f) > 0 {
		t.Errorf("the model: %v", f)
	}
}

// eraseUsed is where the search must find her before the erasure: one place
// for each way she used Vornik.
func eraseUsed(postgres bool) []string {
	places := []string{"chat_audit_log.user_message", "task_messages.content", "task_messages.author_id", "artifacts.name", "tasks.payload", "missions.charter", "operator_profile.notes",
		"user_identities.external_id", "users.display_name", "extracted_documents.metadata_blob",
		"file artifacts/bikeshop/inputs/artifact*/azuriteinput.md", "file artifacts/bikeshop/exec*/artifact*/azuritereport-*.md",
		"file artifacts/bikeshop/extracted/extdoc*/sections/001-azuriteinput.md"}
	if postgres {
		// Personal memory and reminders need PostgreSQL.
		places = append(places, "dispatcher_reminders.content", "channel_sessions.history", "project_memory_chunks.content", "project_memory_chunks.tsv", "knowledge_entities.canonical_name",
			"chat_memory_write_confirmations.operator_id", "chat_memory_write_audit.operator_id", "project_wizard_sessions.transcript", "fixit_sessions.transcript",
			"project_memory_quarantine.content", "approver_devices.label", "project_skills.author", "cross_project_calls.payload", "project_spawns.params")
	}
	return places
}

// eraseReason says why a place still holds the person after a complete
// erasure.
type eraseReason struct {
	why string
	// ids: the place holds an account, key or chat id, never a name or a text.
	ids bool
	// holds is in each text found, so that another text in the same place fails.
	holds string
}

const (
	// The product's own reason, which both reports give the person.
	eraseDocumented = "datasubject.UncoveredTable"
	eraseAccount    = "docs/public/security-model.md, The person's account: the account row stays, because tasks and audit records refer to it"
	// Shared work stays: only the mark is allowed in it, no name and no id.
	eraseMasked = "the design of the erasure, §15.22: a record of work, or a cached answer, that no longer names the person"
)

// eraseLeft is every place that may still hold her. A place that is not here
// fails the journey, and so does one here that holds nothing.
var eraseLeft = map[string]eraseReason{
	"admin_audit.after_state":             {why: eraseDocumented},
	"admin_audit.principal":               {why: eraseDocumented, ids: true},
	"admin_audit.target":                  {why: eraseDocumented, ids: true},
	"channel_disclosure_log.session_id":   {why: eraseDocumented, ids: true},
	"chat_memory_write_audit.operator_id": {why: eraseDocumented, ids: true},
	"chat_memory_write_audit.session_id":  {why: eraseDocumented, ids: true},
	"fixit_sessions.transcript":           {why: eraseMasked},
	"project_memory_quarantine.content":   {why: eraseMasked},
	"cross_project_calls.payload":         {why: eraseMasked},
	"project_spawns.params":               {why: eraseMasked},
	"data_subject_identifiers.value":      {why: eraseDocumented},
	"data_subject_links.row_id":           {why: eraseDocumented, ids: true},
	"data_subject_requests.report_json":   {why: eraseDocumented, ids: true},
	"data_subjects.display_name":          {why: eraseDocumented},
	"memory_ingest_audit.source_name":     {why: eraseDocumented},
	"tasks.created_by_actor":              {why: eraseDocumented, ids: true},
	"tasks.created_by_api_key_id":         {why: eraseDocumented, ids: true},
	"tool_audit_log.tool_input":           {why: eraseDocumented},
	"tool_audit_log.tool_output":          {why: eraseDocumented},
	"users.id":                            {why: eraseAccount, ids: true},
	"api_keys.id":                         {why: eraseDocumented, ids: true},
	"task_llm_usage.api_key_id":           {why: eraseDocumented, ids: true},
	"task_llm_usage.session_id":           {why: eraseDocumented, ids: true},
	"file daemon.log":                     {why: eraseDocumented},
	"file vornik.yaml":                    {why: eraseDocumented, ids: true},
	"missions.created_by":                 {why: eraseDocumented, ids: true},
	"chat_audit_log.user_message":         {why: eraseMasked, holds: "azuriteproxy"},
	"chat_audit_log.response":             {why: eraseMasked}, // the model endpoint and her mission
	"chat_system_prompts.body":            {why: eraseMasked}, // the charter in the prompts of her mission
	"execution_live_events.payload":       {why: eraseMasked},
	"executions.result":                   {why: eraseMasked},
	"executions.state_snapshot":           {why: eraseMasked},
	"intent_verdicts.tool_args":           {why: eraseMasked},
	"mission_messages.content":            {why: eraseMasked},
	"missions.charter":                    {why: eraseMasked},
	"step_prompts.body":                   {why: eraseMasked},
	"tasks.payload":                       {why: eraseMasked},
}

// erasePlaces names the files as datasubject.UncoveredPlaces does.
var erasePlaces = map[string]string{"file daemon.log": "the daemon's log", "file vornik.yaml": "the configuration"}

// eraseUnexpected is each find that eraseLeft does not allow.
func eraseUnexpected(left eraseHits) (out []string) {
	for where, texts := range left {
		r, ok := eraseLeft[where]
		if ok && r.why == eraseDocumented {
			table, _, _ := strings.Cut(where, ".")
			ok = datasubject.UncoveredTable[table] != "" || datasubject.UncoveredPlaces[erasePlaces[where]] != ""
		}
		for _, text := range texts {
			words := strings.Contains(text, "azurite") || strings.Contains(text, "quillfeath") || strings.Contains(text, "zoë")
			masked := strings.HasPrefix(text, eraseOnlyMark)
			if !ok || r.ids && words || r.why == eraseMasked && !masked || !strings.Contains(text, r.holds) {
				out = append(out, fmt.Sprintf("after the erasure %s holds: %q", where, text))
			}
		}
	}
	sort.Strings(out)
	return out
}

// eraseCanFail plants the person in a new table and in new files, each in
// another form, and expects the check to name every one.
func eraseCanFail(t *testing.T, w *testbed.World, db *sql.DB, p *erasePerson, left eraseHits) {
	t.Helper()
	for _, q := range []string{"CREATE TABLE erase_proof (plain TEXT, escaped TEXT, ids TEXT)",
		`INSERT INTO erase_proof VALUES ('my friend zOË', 'my friend Zo\u00eb', '` + p.account + `')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{"erase-proof-1": "write to " + p.email, "erase-proof-" + p.mark: ""}
	for i, pad := range []string{"", "a", "ab"} {
		files[fmt.Sprintf("erase-proof-base64-%d", i)] = base64.StdEncoding.EncodeToString([]byte(pad + p.name() + " was here"))
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(w.Dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The same words in a place that may hold ids only, and her name in one
	// that may hold the mark only.
	for _, q := range []string{"UPDATE task_llm_usage SET session_id = session_id || ' of " + p.last + "' WHERE session_id LIKE '%" + fmt.Sprint(p.telegram) + "%'",
		"UPDATE missions SET charter = charter || ' " + p.first + "' WHERE id = '" + p.mission + "'"} {
		res, err := db.Exec(q)
		if err != nil {
			t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			t.Errorf("planted nothing: %s", q)
		}
	}
	planted, _ := eraseSearch(t, w, db, true, p)
	got := strings.Join(eraseUnexpected(planted), "\n")
	for _, where := range []string{"erase_proof.plain", "erase_proof.escaped", "erase_proof.ids", "file erase-proof-1", "file name erase-proof-azurite",
		"file erase-proof-base64-0", "file erase-proof-base64-1", "file erase-proof-base64-2", "task_llm_usage.session_id", "missions.charter"} {
		if !strings.Contains(got, "after the erasure "+where+" holds") {
			t.Errorf("the search missed what was planted in %s; it says:\n%s", where, got)
		}
	}
	if len(planted) < len(left) {
		t.Errorf("the second search found her in %d places, the first in %d", len(planted), len(left))
	}
	if _, err := db.Exec("DROP TABLE erase_proof"); err != nil {
		t.Fatal(err)
	}
}

// eraseKept: nothing of the person went away.
func eraseKept(t *testing.T, w *testbed.World, db *sql.DB, postgres bool, p *erasePerson, before eraseHits) {
	t.Helper()
	after, _ := eraseSearch(t, w, db, postgres, p)
	for where, texts := range before {
		if len(after[where]) < len(texts) {
			t.Errorf("%s held %d values of %s, now %d", where, len(texts), p.name(), len(after[where]))
		}
	}
}

// eraseByLabel erases somebody who never used Vornik and is only named, by the
// label of the subject, in another person's message.
func eraseByLabel(t *testing.T, w *testbed.World, db *sql.DB) {
	t.Helper()
	const read = "SELECT user_message FROM chat_audit_log WHERE user_message LIKE '%berylsecond%'"
	sub := eraseID(t, eraseCtl(t, w, "subject", "create", "--name", "Cyril Hollowbrook"), "ds_")
	eraseCtl(t, w, "subject", "identify", sub, "--kind", "email", "--value", "cyril.hollowbrook@example.com")
	eraseLink(t, w, db, sub, "chat_audit_log", strings.Replace(read, "user_message", "id", 1), "--shared")
	req := eraseRequest(t, w, sub, "--kind", "erasure", "--ground", "art17_1_b_consent_withdrawn")
	out := eraseCtl(t, w, eraseCommand(req)...)
	if got := eraseRows(t, db, read); len(got) != 1 || strings.Contains(got[0], "Hollowbrook") || !strings.Contains(got[0], "Ask ") {
		t.Errorf("a person known by name only: the message reads %q after\n%s", got, out)
	}
}

func eraseCommand(req string) []string {
	return []string{"subject", "erase", req, "--yes", "--apply",
		"--residual-assessment", "GDPR Art 17(3)(a): their own recorded speech", "--assessed-by", "the e2e administrator"}
}

// eraseCheckExport: the report holds what the person gave, and nothing of the
// other one.
func eraseCheckExport(t *testing.T, export string, a, b *erasePerson, postgres bool) {
	t.Helper()
	want := []string{a.name(), a.email, fmt.Sprint(a.telegram), a.account, a.keyID, "azuriteconsole", "azuriteconsoleanswer",
		"azuritetelegram", "azuriteprofile", "azuriteinput", "azuritereport",
		"azuritetask", "azuritemission", "azuritemessage"}
	if postgres {
		want = append(want, "azuritenuts", "azuritereminder")
	}
	for _, n := range want {
		if !strings.Contains(export, n) {
			t.Errorf("the export does not hold %q", n)
		}
	}
	if !strings.Contains(export, "This report does not list these records") {
		t.Error("the export does not say which of her records it leaves out")
	}
	// A program's call to the model endpoint is stored without its caller.
	if strings.Contains(export, "azuriteproxy") || !strings.Contains(export, "to the model endpoint of this installation are stored without their caller") {
		t.Error("the export does not say that it leaves out the calls to the model endpoint")
	}
	low := strings.ToLower(export)
	for _, n := range b.needles() {
		if i := strings.Index(low, strings.ToLower(n)); i >= 0 {
			t.Errorf("the export holds %q of %s: %.200q", n, b.name(), low[max(0, i-100):])
		}
	}
}
