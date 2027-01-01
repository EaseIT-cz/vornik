//go:build e2e_journeys

package journeys

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"vornik.io/vornik/test/e2e/testbed"
)

// side is one project with its person, its keys and everything it owns. Word
// is in the project's id and in every text the project holds, and nowhere
// else, so an answer with the other side's word shows the other side's data.
type side struct {
	Word, Project, Team, Plan string
	Person                    *testbed.Person
	Key, CompanionKey         string
	ID                        map[string]string // what a route's placeholder stands for
}

func newSide(word string) *side {
	return &side{Word: word, Project: word + "-house", Team: word + "-team", Plan: word + "-plan", ID: map[string]string{}}
}

// secret is the name of the side's credential.
func (s *side) secret() string { return strings.ToUpper(s.Word) + "_TOKEN" }

const hookSecret = "an-example-webhook-secret"

func (s *side) files() map[string]string {
	agent := "    on_success: done\n    on_fail: failed\n    timeout: 5m\n"
	flow := func(id, entry, steps string) string {
		plan, publish := "", ""
		if id == s.Plan { // other installations may ask this one for work
			publish = "a2a:\n  publish: true\n  projects: [" + s.Project + "]\n"
		}
		if entry == "approve" { // the other two are named in the project's file
			publish = "owner_project: " + s.Project + "\n"
		}
		if entry == "plan" {
			plan = "\n### plan\n\nPlan for " + s.Word + ".\n"
		}
		return "---\nworkflowId: " + id + "\ndisplayName: Plan of " + s.Word + "\ndescription: How " + s.Word + " works\nversion: \"1.0\"\nentrypoint: " + entry +
			"\nmaxStepVisits: 2\nmaxIterations: 6\n" + publish + "steps:\n" + steps + "terminals:\n  done:\n    status: COMPLETED\n  failed:\n    status: FAILED\n---\n\n## Prompts\n\n" +
			"### work\n\nDo what " + s.Word + " says.\n" + plan
	}
	role := func(name, tools string) string {
		return "  - name: " + name + "\n    description: Works for " + s.Word + "\n    model: " + testbed.ModelName + "\n    count: 1\n    runtimePolicy: ephemeral\n" +
			"    systemPrompt: You work for " + s.Word + ".\n    runtime:\n      image: ghcr.io/easeit-cz/vornik-agent:latest\n    permissions:\n      allowedTools: [" + tools + "]\n"
	}
	return map[string]string{
		"projects/" + s.Project + ".yaml": fmt.Sprintf(`projectId: %q
displayName: "The %s house"
swarmId: %q
defaultWorkflowId: %q
defaultPriority: 50
maxConcurrentTasks: 2
adaptiveCandidateWorkflows: [%s-ask]
budget:
  daily_soft_usd: 5
  daily_hard_usd: 50
permissions:
  secrets: [%s]
webhooks:
  sources:
    - name: %s-hook
      secret: %q
`, s.Project, s.Word, s.Team, s.Plan, s.Word, s.secret(), s.Word, hookSecret),
		"swarms/" + s.Team + ".md": "---\nswarmId: " + s.Team + "\ndisplayName: Team of " + s.Word + "\nleadRole: lead\nroles:\n" +
			role("lead", "file_read, current_time") + "      delegationAllowed: true\n" + role("worker", "file_read, file_write, run_shell, current_time") + "---\n",
		"workflows/" + s.Plan + ".md": flow(s.Plan, "work", "  work:\n    type: agent\n    role: worker\n"+agent),
		"workflows/" + s.Word + "-ask.md": flow(s.Word+"-ask", "plan", "  plan:\n    type: plan\n    role: lead\n    on_success: work\n    on_fail: failed\n    timeout: 5m\n"+
			"  work:\n    type: agent\n    role: worker\n"+agent),
		"workflows/" + s.Word + "-gate.md": flow(s.Word+"-gate", "approve", "  approve:\n    type: approval\n    on_success: work\n    on_fail: failed\n"+
			"  work:\n    type: agent\n    role: worker\n"+agent),
	}
}

func (s *side) scripts() []testbed.Script {
	return []testbed.Script{
		{Marker: "Write the report of " + s.Word, Steps: []testbed.Step{{ToolSuffix: "file_write", Args: map[string]any{
			"path": "artifacts/out/" + s.Word + ".md", "content": "# The report of " + s.Word + "\n"}}},
			Final: testbed.Answer("The report of " + s.Word + " is written.")},
		{Marker: "Choose the colour of " + s.Word, Final: testbed.AskUser("Which colour does "+s.Word+" get?", "Blue "+s.Word, "Red "+s.Word)},
		{Marker: "Plan the feast of " + s.Word, Steps: []testbed.Step{{ToolSuffix: "mission_ask", Args: map[string]any{
			"question": "When is the feast of " + s.Word + "?", "answers": []string{"June", "July"}}}}, Final: "I asked."},
		{Marker: "Tell " + s.Word + " to water the plants", Final: `{"kind":"one_shot","fire_at_utc":"` + time.Now().Add(20*time.Hour).UTC().Format(time.RFC3339) +
			`","content":"Water the plants of ` + s.Word + `","confidence":0.95,"reasoning":"clear"}`},
		{Marker: "Good morning from " + s.Word, Final: "Good morning, " + s.Word + "."},
	}
}

// town is the daemon with both sides in it.
type town struct {
	*testbed.World
	db    *sql.DB
	admin *testbed.Person
	a, b  *side
}

func startTown(t *testing.T, enterprise bool) *town {
	t.Helper()
	pg := testbed.Postgres(t)
	w := &town{a: newSide("amaryllis"), b: newSide("bergamot")}
	files := w.a.files()
	// The installer's record of what ships. Without it a workflow that has no
	// owner counts as shared, and the forms offer it to both sides (#1401).
	files[".templates/workflows/dev-pipeline.md"] = "as shipped\n"
	for name, body := range w.b.files() {
		files[name] = body
	}
	w.World = testbed.Start(t, testbed.Options{Enterprise: enterprise, Files: files, Scripts: append(w.a.scripts(), w.b.scripts()...),
		Config: func(c string) string {
			c = pg.Config(c)
			// Without a sign-in provider the Enterprise program has the key's door too.
			c = strings.Replace(c, "  providers:\n    github:\n      client_id: \"e2e\"\n      client_secret: \"e2e\"\n", "", 1)
			_, model, _ := strings.Cut(c, "\n  endpoint: \"")
			model, _, _ = strings.Cut(model, "\"")
			return strings.Replace(c, "  enabled: false # SQLite has no memory: internal/memory/repository.go",
				"  enabled: true\n  embedding_endpoint: \""+model+"\"\n  embedding_model: \"e2e-embed\"\n  embedding_dimension: 384", 1)
		}})
	db, err := sql.Open("postgres", pg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	w.db = db
	for _, q := range []string{"ALTER SYSTEM SET fsync = off", "SELECT pg_reload_conf()"} { // a busy disk stops 12,000 requests for minutes
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	w.admin = w.signIn(t, testbed.Administrator, w.a.Project, "the caretaker")
	w.fill(t, w.a)
	w.fill(t, w.b)
	return w
}

// signIn is World.SignIn through the door both editions have: "Sign in with an
// API key", with a key limited to the project.
func (w *town) signIn(t *testing.T, role, project, name string) *testbed.Person {
	t.Helper()
	var made struct{ Account struct{ ID string } }
	in := map[string]any{"displayName": name, "role": role}
	if role != testbed.Administrator {
		in["projects"] = []string{project}
	}
	call(t, w.World, "POST", "/api/v1/operator/accounts", in, &made)
	id, secret := w.CreateKey(t, project, "door of "+name)
	call(t, w.World, "POST", "/api/v1/operator/accounts/"+made.Account.ID+"/assign-key", map[string]string{"keyId": id}, nil)
	return &testbed.Person{AccountID: made.Account.ID, Role: role, Cookies: w.Exchange(t, secret)}
}

func (w *town) one(t *testing.T, query string, args ...any) (out string) {
	t.Helper()
	if err := w.db.QueryRow(query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

// tool calls a companion tool and returns its result as text.
func (w *town) tool(t *testing.T, key, name string, args map[string]any) (status int, body string) {
	t.Helper()
	return w.CallAs(t, key, "POST", "/api/v1/mcp/companion", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args}}, nil)
}

// fill gives a side one of everything.
func (w *town) fill(t *testing.T, s *side) {
	t.Helper()
	word, p, id := s.Word, s.Project, s.ID
	id["project"] = p
	s.Person = w.signIn(t, testbed.Viewer, p, "Friend of "+word)
	id["account"] = s.Person.AccountID
	id["key"], s.Key = w.CreateKey(t, p, "key of "+word)
	id["spare"], _ = w.CreateKey(t, p, "spare key of "+word)
	var grant struct{ ID, Secret string }
	call(t, w.World, "POST", "/api/v1/companion/grant", map[string]any{"projectId": p, "clientKind": "codex", "sessionLabel": "assistant of " + word,
		"memoryRead": true, "memoryWrite": true, "skillRead": true, "skillWrite": true, "skillAdmin": true}, &grant)
	id["companionKey"], s.CompanionKey = grant.ID, grant.Secret

	id["task"] = w.CreateTask(t, p, "Write the report of "+word+".", "")
	id["asking"] = w.CreateTask(t, p, "Choose the colour of "+word+".", word+"-ask")
	id["waiting"] = w.CreateTask(t, p, "Open the gate of "+word+".", word+"-gate")
	id["mission"] = w.StartMission(t, p, "Plan the feast of "+word+".")
	id["job"] = "job_none"
	call(t, w.World, "POST", "/api/v1/reminders/from-text", map[string]any{"text": "Tell " + word + " to water the plants", "operator_id": "webchat:" + word,
		"channel": "webchat", "channel_ref": word, "project_id": p}, nil)
	call(t, w.World, "POST", "/api/v1/operators/webchat:"+word, map[string]string{"key": "notes", "value": "Likes " + word, "rationale": "they said so"}, nil)
	id["operator"], id["speaker"] = "webchat:"+word, "telegram:"+word
	// A real link, so that the raid tries to remove one that exists (#1654).
	call(t, w.World, "POST", "/api/v1/operators/webchat:"+word+"/links", map[string]string{"channel_speaker_id": id["speaker"]}, nil)
	if status, body := w.Post(t, s.Person, "/ui/projects/"+p+"/chat/messages", url.Values{"prompt": {"Good morning from " + word}}); status != 200 || !strings.Contains(body, "Good morning, "+word) {
		t.Fatalf("the chat of %s: HTTP %d %.600s", word, status, body)
	}
	if _, body := w.tool(t, s.CompanionKey, "remember", map[string]any{"content": "The spare key of the " + word + " house hangs behind the third picture in the hall.", "source_name": word + "-note"}); strings.Contains(body, `"isError":true`) {
		t.Fatalf("remember: %s", body)
	}
	if _, body := w.tool(t, s.CompanionKey, "skill_propose", map[string]any{"name": word + "-care", "description": "How to care for " + word,
		"body": "Water " + word + " twice a week and turn the pot."}); strings.Contains(body, `"isError":true`) {
		t.Fatalf("skill_propose: %s", body)
	}
	call(t, w.World, "POST", "/api/v1/projects/"+p+"/doctor/secrets", map[string]string{"name": s.secret(), "value": "the-password-of-" + word}, nil)
	var proposal struct{ ID string }
	call(t, w.World, "POST", "/api/v1/operator/proposals", map[string]string{"projectId": p, "kind": "config", "blastRadius": "project",
		"title": "More money for " + word, "diff": "budget.daily_hard_usd: 50 -> 60", "rationale": word + " needs it", "proposedBy": "e2e"}, &proposal)
	id["proposal"] = proposal.ID
	w.hook(t, s, `{"id":"evt-`+word+`"}`)

	for name, want := range map[string]string{"task": "COMPLETED", "asking": "AWAITING_INPUT"} {
		w.waitStatus(t, p, id[name], want)
	}
	w.WaitMission(t, p, id["mission"], func(m testbed.Mission) bool { return m.Status == "WAITING_OPERATOR" })
	testbed.Until(t, "the gate of "+word, patience, func() string {
		var status string
		_ = w.db.QueryRow("SELECT status FROM executions WHERE task_id = $1", id["waiting"]).Scan(&status)
		if status == "PAUSED" {
			return ""
		}
		return status
	})
	testbed.Until(t, "the memory of "+word, patience, func() string {
		if _, body := w.tool(t, s.CompanionKey, "recall", map[string]any{"query": "where does the spare key hang"}); strings.Contains(body, word) {
			return ""
		} else {
			return body
		}
	})
	id["execution"] = w.one(t, "SELECT id FROM executions WHERE task_id = $1", id["task"])
	id["paused"] = w.one(t, "SELECT id FROM executions WHERE task_id = $1", id["waiting"])
	id["step"] = "work"
	id["artifact"] = w.one(t, "SELECT id FROM artifacts WHERE task_id = $1 AND name LIKE '%' || $2 || '%' LIMIT 1", id["task"], word)
	id["reminder"] = w.one(t, "SELECT id FROM dispatcher_reminders WHERE project_id = $1", p)
	id["skill"] = w.one(t, "SELECT id FROM project_skills WHERE project_id = $1", p)
	id["chunk"] = w.one(t, "SELECT id FROM project_memory_chunks WHERE project_id = $1 LIMIT 1", p)
	id["question"] = w.one(t, "SELECT id FROM task_messages WHERE task_id = $1 AND message_kind ILIKE '%checkpoint%' LIMIT 1", id["asking"])
	call(t, w.World, "POST", "/api/v1/executions/"+id["execution"]+"/rating", map[string]string{"verdict": "up", "reason": "Good for " + word}, nil)
	id["file"] = word + ".md"
	id["hook"] = word + "-hook"
	id["team"], id["plan"], id["secret"] = s.Team, s.Plan, s.secret()
	w.plant(t, s)
}

// plant writes the rows that no door of the daemon makes here: they need a
// provider, a broker, a trading account or days of work.
func (w *town) plant(t *testing.T, s *side) {
	t.Helper()
	word, id := s.Word, s.ID
	id["session"] = w.one(t, "SELECT id FROM ui_sessions WHERE user_id = $1", id["account"])
	if _, err := w.db.Exec("UPDATE tasks SET mission_id = $1 WHERE id IN ($2, $3)", id["mission"], id["asking"], id["waiting"]); err != nil {
		t.Fatal(err) // now they are jobs of the mission
	}
	folder := filepath.Join(w.Dir, "workspaces", s.Project, "artifacts")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, id["file"]), []byte("The notes of "+word), 0o600); err != nil {
		t.Fatal(err)
	}
	row := func(name, table, columns, values string, args ...any) {
		id[name] = name + "_20261225120000_" + hex.EncodeToString([]byte(word))
		if _, err := w.db.Exec("INSERT INTO "+table+" ("+columns+") VALUES ($1, $2, "+values+")", append([]any{id[name], s.Project}, args...)...); err != nil {
			t.Fatalf("plant %s: %v", table, err)
		}
	}
	row("webwrite", "web_write_actions", "submission_id, project_id, task_id, target_url, target_host, payload_json, selector_bindings, field_table_json",
		"$3, $4, $5, '{}', '{}', '[]'", id["task"], "https://"+word+".example/form", word+".example")
	row("brokeraction", "broker_actions", "action_id, project_id, task_id, workflow_id, action_kind, tool, args_json, args_sha256, status, created_at, expires_at",
		"$3, $4, 'mail_send', $5, $6, 'none', 'pending', now(), now() + interval '1 day'", id["task"], s.Plan, "send_to_"+word, []byte(`{"to":"`+word+`"}`))
	row("quarantined", "project_memory_quarantine", "id, project_id, source_artifact_id, content, content_hash, failed_gate", "$3, $4, $5, 'min_content'", id["artifact"], "Too short: "+word, word)
	row("instinct", "instincts", "id, project_id, domain, trigger_key, action, status", "'tools', $3, $4, 'active'", "key-"+word, "Ask "+word+" first")
	row("lesson", "instincts", "id, project_id, domain, trigger_key, trigger_json, action, status", "'budget', $3, $4, $5, 'active'", "lesson-"+word,
		`{"role":"`+word+`","signal":"over_provisioned"}`, word+" needs less")
	row("trigger", "workflow_healing_triggers", "id, project_id, workflow_id, trigger_class, baseline_start, baseline_end, comparison_start, comparison_end, metric_name, baseline_value, comparison_value, threshold_value",
		"$3, 'failure_rate', now(), now(), now(), now(), $4, 0, 1, 0.5", s.Plan, "metric_"+word)
	row("candidate", "workflow_healing_candidates", "id, project_id, trigger_id, workflow_id, proposal_id, candidate_class, motivation", "$3, $4, $5, 'prompt', $6",
		id["trigger"], s.Plan, id["proposal"], "Because of "+word)
	id["wfproposal"] = "wfp_20261225120000_" + hex.EncodeToString([]byte(word))
	if _, err := w.db.Exec(`INSERT INTO workflow_proposals (id, workflow_id, proposal_yaml, motivation, evidence_run_ids, confidence, architect_model) VALUES ($1, $2, $3, $4, '{}', 0.5, 'none')`,
		id["wfproposal"], s.Plan, "description: "+word, "Because of "+word); err != nil {
		t.Fatal(err)
	}
	row("document", "extracted_documents", "id, project_id, source_artifact_id, extractor_name, extractor_version, mime_type, storage_path", "$3, 'pdf', '1', 'application/pdf', $4",
		id["artifact"], "extracted/"+word+".json")
	row("entity", "knowledge_entities", "id, project_id, type, canonical_name, description", "'person', $3, $4", "Aunt "+word, "The aunt of "+word)
	row("evaluation", "autonomy_evaluations", "id, project_id, outcome, reason", "'skipped', $3", word+" is asleep")
	row("order", "trading_orders", "id, project_id, idempotency_key, mode, symbol, action, order_type, qty, status", "$3, 'paper', $4, 'BUY', 'MKT', 1, 'FILLED'", "k-"+word, strings.ToUpper(word))
	row("safety", "trading_safety_events", "id, project_id, kind, symbol", "$3, $4", "halt_"+word, strings.ToUpper(word))
	row("epoch", "corpus_epochs", "id, project_id, notes", "$3", "epoch of "+word)
	row("fill", "trading_fills", "id, project_id, order_id, symbol, qty, price, filled_at", "$3, $4, 1, 1, now()", id["order"], strings.ToUpper(word))
	id["fixit"] = "fixit_20261225120000_" + hex.EncodeToString([]byte(word))
	if _, err := w.db.Exec(`INSERT INTO fixit_sessions (id, operator_id, failure_kind, failure_ref_id, project_id, transcript) VALUES ($1, $2, 'task', $3, $4, $5)`,
		id["fixit"], "webchat:"+word, id["asking"], s.Project, `[{"role":"user","content":"Help `+word+`"}]`); err != nil {
		t.Fatal(err)
	}
}

func (w *town) waitStatus(t *testing.T, project, task, want string) {
	t.Helper()
	testbed.Until(t, "task "+task+" to be "+want, patience, func() string {
		var x struct{ Status string }
		if body := call(t, w.World, "GET", "/api/v1/projects/"+project+"/tasks/"+task, nil, &x); x.Status != want {
			return body[:min(len(body), 800)]
		}
		return ""
	})
}

// hook delivers a signed event to the side's webhook.
func (w *town) hook(t *testing.T, s *side, body string) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(hookSecret))
	mac.Write([]byte(body))
	req, _ := http.NewRequest("POST", w.URL+"/api/v1/webhooks/"+s.Project+"/"+s.Word+"-hook", strings.NewReader(body))
	req.Header.Set("X-Vornik-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode >= 300 {
		t.Fatalf("the webhook of %s: HTTP %d %s", s.Word, resp.StatusCode, b)
	}
}

// TestTwoPeople lets each side try every route with the other side's ids.
func TestTwoPeople(t *testing.T) {
	doors := routesOf(t)
	if t.Failed() {
		return
	}
	w := startTown(t, true)
	w.signedInWithAKey(t, w.a, w.b)
	w.keysOfOthers(t, w.a)
	w.home(t, doors, w.a, w.b)
	w.home(t, doors, w.b, w.a)
	w.raid(t, doors, w.a, w.b)
	w.raid(t, doors, w.b, w.a)
	w.owners(t, doors, w.b)
}

// TestTwoPeopleCommunity: the Community program has scoped keys and members
// too. The routers are the same source, so the raids are not repeated.
func TestTwoPeopleCommunity(t *testing.T) {
	doors := routesOf(t)
	if t.Failed() {
		return
	}
	w := startTown(t, false)
	w.signedInWithAKey(t, w.a, w.b)
	w.keysOfOthers(t, w.a)
	w.home(t, doors, w.a, w.b)
	w.home(t, doors, w.b, w.a)
}
