//go:build e2e_http || e2e_ui

package testbed

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
)

// The example projects. Shop is where Seed puts its data; Garden has none,
// and a person signed in for Shop must not see it.
const (
	Shop   = "bikeshop"
	Garden = "garden"
)

// Workflows of the example projects.
const (
	WorkflowAnswer  = "e2e-answer"  // one agent step; its message is the answer
	WorkflowPlan    = "e2e-plan"    // a lead's planning step, which can ask the user (AskUser)
	WorkflowRelease = "e2e-release" // an approval, then the agent step
	WorkflowStrict  = "e2e-strict"  // one step whose result must have a "count"; without it the task fails
)

// Project is a project file whose tasks Answer.
func Project(id, name string) string {
	return fmt.Sprintf(`projectId: %q
displayName: %q
swarmId: "e2e-swarm"
defaultWorkflowId: %q
defaultPriority: 50
maxConcurrentTasks: 2
budget:
  daily_soft_usd: 5
  daily_hard_usd: 50
`, id, name, WorkflowAnswer)
}

var exampleFiles = map[string]string{
	"projects/" + Shop + ".yaml":   Project(Shop, "Bike shop"),
	"projects/" + Garden + ".yaml": Project(Garden, "Garden"),
	"swarms/e2e-swarm.md": `---
swarmId: e2e-swarm
displayName: Example team
leadRole: lead
roles:
  - name: lead
    description: Plans the work and asks the user
    model: ` + ModelName + `
    count: 1
    runtimePolicy: ephemeral
    systemPrompt: You plan the work.
    runtime:
      image: ghcr.io/easeit-cz/vornik-agent:latest
    permissions:
      allowedTools: [file_read, current_time]
      delegationAllowed: true
  - name: worker
    description: Does the work and writes the result
    model: ` + ModelName + `
    count: 1
    runtimePolicy: ephemeral
    systemPrompt: You do the work.
    runtime:
      image: ghcr.io/easeit-cz/vornik-agent:latest
    permissions:
      allowedTools: [file_read, file_write, run_shell, current_time]
  - name: counter
    description: Counts things
    model: ` + ModelName + `
    count: 1
    runtimePolicy: ephemeral
    systemPrompt: You count.
    requiredOutputKeys: [count]
    runtime:
      image: ghcr.io/easeit-cz/vornik-agent:latest
    permissions:
      allowedTools: [file_read]
---
`,
	"workflows/" + WorkflowAnswer + ".md": workflow(WorkflowAnswer, "Answer a request", "work", ""),
	"workflows/" + WorkflowStrict + ".md": workflow(WorkflowStrict, "Count something", "work", ""),
	"workflows/" + WorkflowPlan + ".md": workflow(WorkflowPlan, "Plan, and ask when something is open", "plan", `  plan:
    type: plan
    role: lead
    on_success: work
    on_fail: failed
    timeout: 5m
`),
	"workflows/" + WorkflowRelease + ".md": workflow(WorkflowRelease, "Release after an approval", "approve", `  approve:
    type: approval
    on_success: work
    on_fail: failed
`),
}

// workflow runs steps, and then the agent step "work".
func workflow(id, name, entry, steps string) string {
	role := "worker"
	if id == WorkflowStrict {
		role = "counter"
	}
	prompts := ""
	if entry == "plan" {
		prompts = "\n### plan\n\nPlan the request; ask the user when something is open.\n"
	}
	return fmt.Sprintf(`---
workflowId: %s
displayName: %s
description: %s
version: "1.0"
entrypoint: %s
maxStepVisits: 2
maxIterations: 6
steps:
%s  work:
    type: agent
    role: %s
    on_success: done
    on_fail: failed
    timeout: 5m
terminals:
  done:
    status: COMPLETED
  failed:
    status: FAILED
---

## Prompts

### work

Do what the request says.
%s`, id, name, name, entry, steps, role, prompts)
}

// Answer is a step's result with this message, as the agent program expects it.
func Answer(message string) string {
	b, _ := json.Marshal(map[string]any{"message": message})
	return string(b)
}

// AskUser is a lead's result that parks the task until the user answers.
func AskUser(question string, options ...string) string {
	opts := []map[string]string{}
	for i, o := range options {
		opts = append(opts, map[string]string{"id": fmt.Sprintf("option-%d", i+1), "label": o})
	}
	b, _ := json.Marshal(map[string]any{"outcome": "checkpoint", "message": question,
		"checkpoint": map[string]any{"kind": "decision", "question": question, "options": opts}})
	return string(b)
}

// Markers of the example data's scripts: text a prompt has to contain.
const (
	markReport   = "Write the June sales report"
	markQuestion = "Choose the poster for the shop window"
	markWatch    = "Watch the price of the blue bike"
	markAsk      = "Plan the summer sale with me"
)

func exampleScripts() []Script {
	return []Script{
		{Marker: markReport, Steps: []Step{{ToolSuffix: "file_write", Args: map[string]any{
			"path": "artifacts/out/june-sales.md", "content": "# June sales\n\n| Bike | Sold |\n|---|---|\n| Blue | 12 |\n| Red | 7 |\n"}}},
			Final: Answer("The June report is written: 19 bikes sold.")},
		{Marker: markQuestion, Final: AskUser("Which poster shall we use?", "The blue one", "The red one")},
		{Marker: markAsk, Steps: []Step{{ToolSuffix: "mission_ask", Args: map[string]any{
			"question": "Shall the sale start in June or in July?", "answers": []string{"June", "July"}}}},
			Final: "I asked when the sale starts."},
		{Marker: markWatch, Steps: []Step{
			{ToolSuffix: "report_to_operator", Args: map[string]any{"text": "The blue bike costs 400 today."}},
			{ToolSuffix: "mission_wait", Args: map[string]any{"until": time.Now().Add(20 * time.Hour).UTC().Format(time.RFC3339), "reason": "the price changes once a day"}}},
			Final: "I look again tomorrow."},
	}
}

// Example is what Seed made, by the state a customer meets.
type Example struct {
	TaskDone, TaskFailed, TaskAsking, TaskApproval string // task ids in Shop
	MissionActive, MissionAsking, MissionAsleep    string // mission ids in Shop
	MissionPaused, MissionEnded                    string
	Artifact                                       string // the result file of TaskDone
	Proposal                                       string // a held configuration change
	KeyID, Key                                     string // an API key of Shop
}

// Seed fills Shop through the daemon's own doors: tasks that are done,
// failed, waiting for an answer and for an approval; missions that are
// active, asking, asleep, paused and ended; a held change, an API key, and
// the cost all of that had. Memory is not among them: on SQLite the daemon
// cannot write it, so the console shows it as switched off.
func (w *World) Seed(t testing.TB) *Example {
	t.Helper()
	x := &Example{}
	x.TaskDone = w.CreateTask(t, Shop, markReport+".", "")
	x.TaskAsking = w.CreateTask(t, Shop, markQuestion+".", WorkflowPlan)
	x.TaskApproval = w.CreateTask(t, Shop, "Put the June report on the web page.", WorkflowRelease)
	x.TaskFailed = w.CreateTask(t, Shop, "Count the frames in the cellar.", WorkflowStrict)
	w.WaitTask(t, x.TaskDone, "COMPLETED")
	w.WaitTask(t, x.TaskAsking, "AWAITING_INPUT")
	w.WaitTask(t, x.TaskFailed, "FAILED")
	w.WaitApproval(t, x.TaskApproval)

	x.MissionAsleep = w.StartMission(t, Shop, markWatch+".")
	x.MissionAsking = w.StartMission(t, Shop, markAsk+".")
	x.MissionPaused = w.StartMission(t, Shop, "Collect ideas for the shop's anniversary.")
	x.MissionEnded = w.StartMission(t, Shop, "Find a new supplier for bells.")
	x.MissionActive = w.StartMission(t, Shop, "Keep the opening hours up to date.")
	w.WaitMission(t, Shop, x.MissionAsking, func(m Mission) bool { return m.Status == "WAITING_OPERATOR" })
	for _, id := range []string{x.MissionAsleep, x.MissionPaused, x.MissionEnded, x.MissionActive} {
		w.WaitMission(t, Shop, id, func(m Mission) bool { return m.Turn > 0 && !m.Running })
	}
	w.must(t, "POST", missionPath(Shop, x.MissionPaused)+"/pause", map[string]any{}, nil)
	w.must(t, "POST", missionPath(Shop, x.MissionEnded)+"/stop", map[string]any{}, nil)

	x.KeyID, x.Key = w.CreateKey(t, Shop, "till")
	x.Proposal = w.Propose(t, "Raise the shop's daily budget")

	err := w.DB(t).QueryRow("SELECT id FROM artifacts WHERE task_id = ? AND name LIKE '%june-sales%'", x.TaskDone).Scan(&x.Artifact)
	if err != nil {
		t.Fatalf("the finished task has no june-sales file: %v", err)
	}
	if f := w.Model.Failures(); len(f) > 0 {
		t.Fatalf("the scripted model could not follow a script: %v", f)
	}
	return x
}

// CreateTask starts a task; workflow "" is the project's own.
func (w *World) CreateTask(t testing.TB, project, prompt, workflow string) string {
	t.Helper()
	var out struct {
		TaskID string `json:"taskId"`
	}
	w.must(t, "POST", "/api/v1/projects/"+project+"/tasks", map[string]any{"taskType": "request", "workflowId": workflow,
		"context": map[string]string{"prompt": prompt}}, &out)
	return out.TaskID
}

// TaskStatus is the task's status and its last error.
func (w *World) TaskStatus(t testing.TB, id string) (status, lastError string) {
	t.Helper()
	var e sql.NullString
	if err := w.DB(t).QueryRow("SELECT status, last_error FROM tasks WHERE id = ?", id).Scan(&status, &e); err != nil {
		t.Fatalf("task %s: %v", id, err)
	}
	return status, e.String
}

// WaitTask waits until the task has this status.
func (w *World) WaitTask(t testing.TB, id, want string) {
	t.Helper()
	Until(t, "task "+id+" to be "+want, 2*time.Minute, func() string {
		got, e := w.TaskStatus(t, id)
		if got == want {
			return ""
		}
		return strings.TrimSpace(got + " " + e)
	})
}

// WaitApproval waits until the task stands at an approval step.
func (w *World) WaitApproval(t testing.TB, id string) {
	t.Helper()
	Until(t, "task "+id+" to wait for an approval", 2*time.Minute, func() string {
		var status string
		err := w.DB(t).QueryRow("SELECT status FROM executions WHERE task_id = ? ORDER BY created_at DESC LIMIT 1", id).Scan(&status)
		if err == nil && status == "PAUSED" {
			return ""
		}
		return fmt.Sprintf("execution %q, %v", status, err)
	})
}

// Mission is what the API says about one.
type Mission struct {
	ID              string `json:"id"`
	Status          string `json:"status"`
	Turn            int64  `json:"turn"`
	Running         bool   `json:"running"`
	DailyTokenLimit int64  `json:"dailyTokenLimit"`
	FailedTurns     int    `json:"failedTurns"`
}

func missionPath(project, id string) string {
	return "/api/v1/projects/" + project + "/missions/" + id
}

// StartMission starts one and returns its id.
func (w *World) StartMission(t testing.TB, project, charter string) string {
	t.Helper()
	var m Mission
	w.must(t, "POST", "/api/v1/projects/"+project+"/missions", map[string]any{"charter": charter}, &m)
	return m.ID
}

// WaitMission waits until ok says yes, and returns the mission as it was then.
func (w *World) WaitMission(t testing.TB, project, id string, ok func(Mission) bool) (m Mission) {
	t.Helper()
	Until(t, "mission "+id, 2*time.Minute, func() string {
		m = Mission{}
		_, body := w.Call(t, "GET", missionPath(project, id), nil, &m)
		if ok(m) {
			return ""
		}
		return body[:min(len(body), 600)]
	})
	return m
}

// CreateKey makes an API key of a project.
func (w *World) CreateKey(t testing.TB, project, name string) (id, secret string) {
	t.Helper()
	var out struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	w.must(t, "POST", "/api/v1/projects/"+project+"/keys", map[string]string{"name": name}, &out)
	if out.ID == "" || out.Secret == "" {
		t.Fatalf("the new key has no id or no secret")
	}
	return out.ID, out.Secret
}

// Propose holds a configuration change for an administrator's decision.
func (w *World) Propose(t testing.TB, title string) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	w.must(t, "POST", "/api/v1/operator/proposals", map[string]string{"projectId": Shop, "kind": "config", "blastRadius": "project",
		"title": title, "diff": "budget.daily_hard_usd: 50 -> 60", "rationale": "The June report used half of it.", "proposedBy": "e2e"}, &out)
	return out.ID
}

// Person is somebody signed in to the console.
type Person struct {
	AccountID string
	Role      string
	Cookies   []*http.Cookie
}

// Roles a person can have. A Viewer works in the projects named at SignIn and
// administers nothing.
const (
	Administrator = auth.RoleAdmin
	Viewer        = auth.RoleUser
)

// SignIn makes an account with this role and a browser session for it. The
// Community edition's session comes from its own door, the exchange of an API
// key; the Enterprise edition's is made as a provider's sign-in ends, because
// the daemon refuses an identity provider on this host.
func (w *World) SignIn(t testing.TB, role string, projects ...string) *Person {
	t.Helper()
	var made struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	w.must(t, "POST", "/api/v1/operator/accounts", map[string]any{"displayName": "Example " + role, "role": role, "projects": projects}, &made)
	p := &Person{AccountID: made.Account.ID, Role: role}
	if w.opts.Enterprise {
		p.Cookies = w.providerSession(t, p)
		return p
	}
	home := Shop
	if len(projects) > 0 {
		home = projects[0]
	}
	id, secret := w.CreateKey(t, home, "sign-in "+role)
	w.must(t, "POST", "/api/v1/operator/accounts/"+p.AccountID+"/assign-key", map[string]string{"keyId": id}, nil)
	p.Cookies = w.Exchange(t, secret)
	return p
}

// Exchange trades an API key that belongs to an account for a session.
func (w *World) Exchange(t testing.TB, key string) []*http.Cookie {
	t.Helper()
	req, err := http.NewRequest("POST", w.URL+"/api/v1/auth/session", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("exchange the key for a session: HTTP %d", resp.StatusCode)
	}
	return resp.Cookies()
}

// SignInAgain makes a new session for somebody who has an account. key is an
// API key assigned to it, which the Community edition's door takes.
func (w *World) SignInAgain(t testing.TB, p *Person, key string) *Person {
	t.Helper()
	again := &Person{AccountID: p.AccountID, Role: p.Role}
	if w.opts.Enterprise {
		again.Cookies = w.providerSession(t, again)
	} else {
		again.Cookies = w.Exchange(t, key)
	}
	return again
}

func (w *World) providerSession(t testing.TB, p *Person) []*http.Cookie {
	t.Helper()
	store := authsession.New(w.sessions(t), 24*time.Hour, 0)
	raw, err := store.Create(context.Background(), p.AccountID, "github", "127.0.0.1", "e2e", "")
	if err != nil {
		t.Fatal(err)
	}
	marker := "1"
	if p.Role == Administrator {
		marker = "admin"
	}
	return []*http.Cookie{
		{Name: authsession.SessionCookieName, Value: raw, Path: "/", HttpOnly: true},
		{Name: authsession.CSRFCookieName, Value: authsession.CSRFToken(raw), Path: "/"},
		{Name: authsession.UIMarkerCookieName, Value: marker, Path: "/"},
		{Name: authsession.CapsCookieName, Value: "", Path: "/"},
	}
}

// Get opens an address of the console as this person, without a browser and
// without following a redirect.
func (w *World) Get(t testing.TB, p *Person, path string) (status int, body string) {
	t.Helper()
	return w.do(t, p, "GET", path, nil)
}

// Post sends a form of the console as this person, as its own pages do.
func (w *World) Post(t testing.TB, p *Person, path string, form url.Values) (status int, body string) {
	t.Helper()
	return w.do(t, p, "POST", path, form)
}

func (w *World) do(t testing.TB, p *Person, method, path string, form url.Values) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, w.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if method == "POST" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", w.URL)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	for _, c := range p.Cookies {
		req.AddCookie(c)
		if method == "POST" && c.Name == authsession.CSRFCookieName {
			req.Header.Set("X-Vornik-CSRF", c.Value)
		}
	}
	noFollow := *client
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}
