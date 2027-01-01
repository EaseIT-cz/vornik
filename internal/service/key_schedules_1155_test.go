package service

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/brokerschedule"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// keyScheduleFixture is a container with a broker project, an operator's
// broker workflow and an ordinary broker key.
func keyScheduleFixture(t *testing.T) (*agentAdminFixture, string) {
	t.Helper()
	f := newAgentAdminFixtureWith(t, func(cfg *config.Config) {
		cfg.API.AuthEnabled = true
		cfg.API.APIKeys = []string{"sk-vornik-test-1155"}
	})
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(f.cfgDir, "configs", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("swarms/house.md", "---\nswarmId: house\nroles:\n  - name: reader\n    runtime:\n      image: test-image\n    permissions:\n      allowedTools: [file_write]\n---\n")
	write("workflows/house-digest.md", `---
workflowId: house-digest
entrypoint: read
broker:
  input_schema: { type: object, additionalProperties: false, properties: { topic: { enum: [mail, news] } } }
  egress: { output: result.json, schema: { type: object, additionalProperties: false, properties: { total: { type: number } } } }
steps:
  read: { type: agent, prompt: "Digest.", role: reader, on_success: done }
terminals:
  done: { status: COMPLETED }
---
`)
	write("projects/house.yaml", "projectId: house\ndisplayName: House\nswarmId: house\nbroker: true\ndefaultWorkflowId: house-digest\n")
	if err := f.c.ConfigReloader.Reload(); err != nil {
		t.Fatal(err)
	}
	raw, err := apikey.Generate("house")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.c.repos.APIKeys.Create(context.Background(), &persistence.APIKey{ID: "akey-house", ProjectID: "house", Name: "house panel",
		KeyHash: apikey.Hash(raw), KeyPrefix: apikey.DisplayPrefix(raw), ClientKind: "home-assistant", CreatedAt: time.Now().UTC(),
		AllowedWorkflows: []string{"house-digest"}}); err != nil {
		t.Fatal(err)
	}
	return f, raw
}

// callCompanion calls a tool as the client does: over HTTP, with the bearer.
func callCompanion(t *testing.T, f *agentAdminFixture, raw, tool string, args any) (string, bool) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/companion", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+raw)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.c.HTTPServer.Handler.ServeHTTP(rec, req)
	var out struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Result.Content) == 0 {
		t.Fatalf("%s: %d %s", tool, rec.Code, rec.Body.String())
	}
	return out.Result.Content[0].Text, out.Result.IsError
}

func proposeHouse(t *testing.T, f *agentAdminFixture, raw string) *persistence.BrokerKeySchedule {
	t.Helper()
	text, isErr := callCompanion(t, f, raw, "propose_schedule", map[string]any{"workflow": "house-digest", "cron": "0 7 * * *", "timezone": "Europe/Prague", "inputs": map[string]any{"topic": "mail"}})
	if isErr {
		t.Fatal(text)
	}
	var out struct{ ID string }
	_ = json.Unmarshal([]byte(text), &out)
	row, err := f.c.repos.BrokerKeySchedules.Get(context.Background(), out.ID)
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return row
}

func houseTasks(t *testing.T, f *agentAdminFixture) []*persistence.Task {
	t.Helper()
	project := "house"
	tasks, err := f.c.repos.Tasks.List(context.Background(), persistence.TaskFilter{ProjectID: &project, PageSize: 50})
	if err != nil {
		t.Fatal(err)
	}
	return tasks
}

// GitHub #1155, end to end in the daemon's own wiring: the key proposes over
// HTTP, the phone approves, the scheduler's tick makes exactly one task with
// the approved inputs, and stopping on the phone or revoking the key ends it.
func TestKeySchedule1155_EndToEnd(t *testing.T) {
	f, raw := keyScheduleFixture(t)
	ctx := context.Background()
	row := proposeHouse(t, f, raw)

	loc, _ := time.LoadLocation("Europe/Prague")
	day := time.Now().In(loc).AddDate(0, 0, 1)
	now := time.Date(day.Year(), day.Month(), day.Day(), 7, 1, 0, 0, loc)
	sched := brokerschedule.New(brokerschedule.Config{Source: keyScheduleSource{c: f.c}, Firer: keyScheduleFirer{c: f.c},
		Clock: func() time.Time { return now }, Logger: f.c.Logger})
	sched.TickOnce(ctx)
	if n := len(houseTasks(t, f)); n != 0 {
		t.Fatalf("%d runs before the approval", n)
	}

	req, err := f.c.approverDeviceService().Request(ctx, row.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	d := f.c.approverDeviceService().Describe(*req)
	page := d.Summary + strings.Join(d.Reasons, "\n")
	for _, want := range []string{`"house panel" asks to run "house-digest" in project "house"`, "at 07:00 every day (Europe/Prague)", `{"topic":"mail"}`, "no end date", "07:00 CE"} {
		if !strings.Contains(page, want) {
			t.Errorf("the approval page lacks %q: %s", want, page)
		}
	}
	tampered := *req
	tampered.Rendered = bytes.Replace(req.Rendered, []byte("mail"), []byte("news"), 1)
	if d := f.c.approverDeviceService().Describe(tampered); !strings.Contains(d.Summary, "cannot be read") {
		t.Errorf("a document that does not match its hash is described: %+v", d)
	}
	f.decideRequest(row.RequestID, true)
	sched.TickOnce(ctx)
	sched.TickOnce(ctx)
	tasks := houseTasks(t, f)
	if len(tasks) != 1 || tasks[0].CreationSource != persistence.TaskCreationSourceScheduled || !strings.Contains(string(tasks[0].Payload), `"topic":"mail"`) ||
		tasks[0].CreatedByAPIKeyID == nil || *tasks[0].CreatedByAPIKeyID != "akey-house" {
		t.Fatalf("tasks after two ticks in one slot: %+v", tasks)
	}

	pages := keySchedulePages{c: f.c}
	views, err := pages.List(ctx)
	if err != nil || len(views) != 1 || views[0].Blocked != "" || views[0].NextRun == nil || views[0].Key != "house panel" {
		t.Fatalf("the phone's list: %+v %v", views, err)
	}
	if ok, err := pages.Stop(ctx, row.ID, f.device.ID); !ok || err != nil {
		t.Fatalf("stop: %v %v", ok, err)
	}
	now = now.AddDate(0, 0, 1)
	sched.TickOnce(ctx)
	if n := len(houseTasks(t, f)); n != 1 {
		t.Fatalf("a stopped schedule ran: %d tasks", n)
	}

	second := proposeHouse(t, f, raw)
	f.decideRequest(second.RequestID, true)
	if err := f.c.repos.APIKeys.Revoke(ctx, "akey-house"); err != nil {
		t.Fatal(err)
	}
	now = now.AddDate(0, 0, 1)
	sched.TickOnce(ctx)
	if n := len(houseTasks(t, f)); n != 1 {
		t.Fatalf("a revoked key's schedule ran: %d tasks", n)
	}
	if views, _ := pages.List(ctx); len(views) != 1 || !strings.Contains(views[0].Blocked, "revoked") {
		t.Fatalf("the phone does not say why it stopped: %+v", views)
	}
}

// GitHub #1155: what the phone's approval does not activate, and why.
func TestKeySchedule1155_ApprovalThatCannotApply(t *testing.T) {
	f, raw := keyScheduleFixture(t)
	ctx := context.Background()
	repo := f.c.repos.BrokerKeySchedules
	refused := func(name string, row *persistence.BrokerKeySchedule, want string) {
		t.Helper()
		req, err := f.c.approverDeviceService().Request(ctx, row.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		_ = f.c.approverDeviceService().Decide(ctx, f.device, req.ID, req.RenderedSHA256, true)
		got, err := repo.Get(ctx, row.ID)
		if err != nil || got.State == persistence.BrokerKeyScheduleActive {
			t.Errorf("%s: became %+v, %v", name, got, err)
		}
		if req, _ = f.c.approverDeviceService().Request(ctx, row.RequestID); !strings.Contains(req.ApplyError, want) {
			t.Errorf("%s: the request says %q, want %q", name, req.ApplyError, want)
		}
	}
	changed := proposeHouse(t, f, raw)
	if _, err := f.c.DB.ExecContext(ctx, `UPDATE broker_key_schedules SET doc = REPLACE(doc, 'mail', 'news') WHERE id = ?`, changed.ID); err != nil {
		t.Fatal(err)
	}
	refused("a stored document changed after the proposal", changed, "not the one that was approved")

	removed := proposeHouse(t, f, raw)
	if _, err := repo.Stop(ctx, removed.ID, "key:akey-house", time.Now()); err != nil {
		t.Fatal(err)
	}
	refused("removed before the decision", removed, "removed before it was approved")

	lost := proposeHouse(t, f, raw)
	if _, err := f.c.DB.ExecContext(ctx, `UPDATE api_keys SET allowed_workflows = '["other"]' WHERE id = 'akey-house'`); err != nil {
		t.Fatal(err)
	}
	refused("the workflow was taken from the key", lost, "may no longer run this workflow")
}

// GitHub #1155: a schedule whose end passed is closed, so it no longer counts
// against the key's active schedules.
func TestKeySchedule1155_AnEndedScheduleIsClosed(t *testing.T) {
	f, raw := keyScheduleFixture(t)
	ctx := context.Background()
	row := proposeHouse(t, f, raw)
	f.decideRequest(row.RequestID, true)
	d, err := brokerschedule.ParseKeyDoc(row.Doc, row.DocSHA256)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour).UTC()
	d.Until = &past
	doc, sum, err := d.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.DB.ExecContext(ctx, `UPDATE broker_key_schedules SET doc = ?, doc_sha256 = ? WHERE id = ?`, string(doc), sum, row.ID); err != nil {
		t.Fatal(err)
	}
	entries, err := keyScheduleSource{c: f.c}.Scheduled(ctx)
	if err != nil || len(entries) != 0 {
		t.Fatalf("an ended schedule is offered to the scheduler: %+v %v", entries, err)
	}
	if got, _ := f.c.repos.BrokerKeySchedules.Get(ctx, row.ID); got.State != persistence.BrokerKeyScheduleStopped || got.StoppedBy != brokerschedule.StoppedByEnd {
		t.Fatalf("after its end: %+v", got)
	}
}
