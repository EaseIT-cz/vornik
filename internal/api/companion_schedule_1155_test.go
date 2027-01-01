package api

// GitHub #1155 (agent-administered design §17.8): the schedule tools behind
// the real MCP endpoint, on real SQLite rows. The phone's own decision and the
// scheduler are in internal/service's end-to-end test.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/brokerschedule"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/taskcreate"
)

type scheduleFixture struct {
	t       *testing.T
	srv     *Server
	keys    persistence.APIKeyRepository
	tasks   persistence.TaskRepository
	repo    persistence.BrokerKeyScheduleRepository
	devices *approverdevice.Service
	on      bool
	exec    func(query string, args ...any)
}

func newScheduleFixture(t *testing.T) *scheduleFixture {
	t.Helper()
	db := sqlitetest.Memory(t)
	f := &scheduleFixture{t: t, on: true, keys: sqlite.NewAPIKeyRepository(db.DB), tasks: sqlite.NewTaskRepository(db.DB),
		repo: sqlite.NewBrokerKeyScheduleRepository(db.DB), devices: approverdevice.New(sqlite.NewApproverDeviceRepository(db.DB))}
	f.exec = func(query string, args ...any) {
		t.Helper()
		_, err := db.Exec(query, args...)
		require.NoError(t, err)
	}
	f.devices.RegisterWithdrawable(persistence.ApprovalKindBrokerSchedule)
	srv, _, _ := newBrokerMCPServer(t)
	srv.apiKeyRepo, srv.taskRepo = f.keys, f.tasks
	srv.taskCreator = taskcreate.New(taskcreate.WithTaskRepository(f.tasks), taskcreate.WithProjectRegistry(srv.projectRegistry))
	srv.egress = &EgressScan{Detector: artifactTestDetector(t)}
	srv.companionPushConfigs = sqlite.NewA2APushConfigRepository(db.DB)
	srv.keySchedules = &KeyScheduleConfig{Repo: f.repo, Approvals: f.devices, Origin: "https://vornik.example", Enabled: func() bool { return f.on }}
	f.srv = srv
	f.pair()
	return f
}

func (f *scheduleFixture) pair() {
	f.t.Helper()
	code, _, err := f.devices.StartPairing(context.Background(), "Phone")
	require.NoError(f.t, err)
	_, err = f.devices.Redeem(context.Background(), code, "10.0.0.1")
	require.NoError(f.t, err)
}

func (f *scheduleFixture) key(id string, change func(*persistence.APIKey)) string {
	f.t.Helper()
	row := &persistence.APIKey{ID: id, ProjectID: "broker-acme", Name: "home", ClientKind: "home-assistant", CreatedAt: time.Now().UTC(),
		AllowedWorkflows: []string{"mail-digest"}}
	if change != nil {
		change(row)
	}
	raw, err := apikey.Generate(row.ProjectID)
	require.NoError(f.t, err)
	row.KeyHash, row.KeyPrefix = apikey.Hash(raw), apikey.DisplayPrefix(raw)
	require.NoError(f.t, f.keys.Create(context.Background(), row))
	return raw
}

func proposal(changes map[string]any) map[string]any {
	args := map[string]any{"workflow": "mail-digest", "cron": "0 7 * * *", "timezone": "Europe/Prague",
		"inputs": map[string]any{"since": "2026-12-01T00:00:00Z", "importance": "high"}}
	for k, v := range changes {
		if v == nil {
			delete(args, k)
		} else {
			args[k] = v
		}
	}
	return args
}

func (f *scheduleFixture) propose(raw string, changes map[string]any) string {
	f.t.Helper()
	text, isErr := callTool(f.t, f.srv, raw, "propose_schedule", proposal(changes))
	require.False(f.t, isErr, text)
	var out struct{ ID, State string }
	require.NoError(f.t, json.Unmarshal([]byte(text), &out))
	require.Equal(f.t, "pending_approval", out.State)
	return out.ID
}

// approve activates a schedule with the hash its approval request carries.
func (f *scheduleFixture) approve(id string) {
	f.t.Helper()
	ctx := context.Background()
	row, err := f.repo.Get(ctx, id)
	require.NoError(f.t, err)
	req, err := f.devices.Request(ctx, row.RequestID)
	require.NoError(f.t, err)
	d, err := brokerschedule.ParseKeyDoc(req.Rendered, req.RenderedSHA256)
	require.NoError(f.t, err)
	require.NoError(f.t, f.repo.Activate(ctx, id, req.RenderedSHA256, "dev_1", d.Replaces, KeyScheduleMaxActive, time.Now().UTC()))
}

func (f *scheduleFixture) list(raw string) map[string]keyScheduleView {
	f.t.Helper()
	text, isErr := callTool(f.t, f.srv, raw, "list_schedules", nil)
	require.False(f.t, isErr, text)
	var out struct{ Schedules []keyScheduleView }
	require.NoError(f.t, json.Unmarshal([]byte(text), &out))
	byID := map[string]keyScheduleView{}
	for _, v := range out.Schedules {
		byID[v.ID] = v
	}
	return byID
}

func (f *scheduleFixture) scheduledTasks() int {
	f.t.Helper()
	tasks, err := f.tasks.List(context.Background(), persistence.TaskFilter{PageSize: 100})
	require.NoError(f.t, err)
	return len(tasks)
}

func (f *scheduleFixture) fire(id, slot string) (string, error) {
	return f.srv.FireKeySchedule(context.Background(), id, "sched:"+id+":"+slot)
}

func TestSchedule1155_NothingRunsBeforeApprovalAndTheDocumentIsTheStoredOne(t *testing.T) {
	f := newScheduleFixture(t)
	ctx := context.Background()
	raw := f.key("akey-a", nil)
	id := f.propose(raw, map[string]any{"notify": map[string]any{"url": "https://hooks.example/secret-path"}})

	row, err := f.repo.Get(ctx, id)
	require.NoError(t, err)
	req, err := f.devices.Request(ctx, row.RequestID)
	require.NoError(t, err)
	assert.Equal(t, string(req.Rendered), string(row.Doc), "what the phone shows is not what is stored")
	assert.Equal(t, req.RenderedSHA256, row.DocSHA256)
	for _, want := range []string{"mail-digest", "0 7 * * *", "Europe/Prague", `"importance":"high"`, "https://hooks.example/secret-path", id, "akey-a"} {
		assert.Contains(t, string(req.Rendered), want)
	}
	assert.Contains(t, req.Sentence, "at 07:00 every day (Europe/Prague)")
	assert.NotContains(t, req.Sentence, "secret-path", "the sentence is pushed to a chat channel")
	assert.NotContains(t, req.Sentence, "importance")

	_, err = f.fire(id, "a")
	require.ErrorIs(t, err, brokerschedule.ErrBlocked)
	assert.Zero(t, f.scheduledTasks(), "a schedule ran before its approval")
	v := f.list(raw)[id]
	assert.Equal(t, "pending_approval", v.State)
	assert.Equal(t, "https://vornik.example/ui/approve/"+req.ID, v.ApprovalURL)
	assert.Nil(t, v.NextRun)

	f.approve(id)
	first, err := f.fire(id, "a")
	require.NoError(t, err)
	again, err := f.fire(id, "a")
	require.NoError(t, err)
	assert.Equal(t, first, again, "one slot made two tasks")
	assert.Equal(t, 1, f.scheduledTasks())
	task, err := f.tasks.Get(ctx, first)
	require.NoError(t, err)
	assert.Equal(t, persistence.TaskCreationSourceScheduled, task.CreationSource)
	assert.Equal(t, "broker-acme", task.ProjectID)
	require.NotNil(t, task.CreatedByAPIKeyID)
	assert.Equal(t, "akey-a", *task.CreatedByAPIKeyID, "the run is not attributed to the key, so its cap does not count it")
	push, err := f.srv.companionPushConfigs.Get(ctx, first)
	require.NoError(t, err)
	assert.Equal(t, "https://hooks.example/secret-path", push.URL)
	assert.Empty(t, push.Token)
	v = f.list(raw)[id]
	assert.Equal(t, "active", v.State)
	assert.NotNil(t, v.NextRun)
	require.NotNil(t, v.LastRun)
	assert.Equal(t, first, v.LastRun.TaskID)
	assert.Equal(t, "hooks.example", v.NotifyHost)
}

func TestSchedule1155_AChangedStoredDocumentDoesNotRun(t *testing.T) {
	f := newScheduleFixture(t)
	raw := f.key("akey-a", nil)
	id := f.propose(raw, nil)
	f.approve(id)
	f.exec(`UPDATE broker_key_schedules SET doc = REPLACE(doc, '"high"', '"all"') WHERE id = ?`, id)
	_, err := f.fire(id, "a")
	require.ErrorIs(t, err, brokerschedule.ErrDocChanged)
	assert.Zero(t, f.scheduledTasks())
}

// Every withdrawal of the key's authority stops the runs, and each case names
// the one control it takes away.
func TestSchedule1155_AWithdrawnGrantStopsTheRuns(t *testing.T) {
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	cases := map[string]func(f *scheduleFixture){
		"owner disabled": func(f *scheduleFixture) {
			repo := newAccountsStubRepo()
			repo.bindings["api_key:akey-a"], repo.disabled["u1"] = "u1", true
			f.srv.accounts = authz.NewAccounts(repo, &accountsStubAudit{})
		},
		"key revoked": func(f *scheduleFixture) { require.NoError(f.t, f.keys.Revoke(context.Background(), "akey-a")) },
		"key expired": func(f *scheduleFixture) { f.exec(`UPDATE api_keys SET expires_at = ? WHERE id = 'akey-a'`, past) },
		"workflow taken away": func(f *scheduleFixture) {
			f.exec(`UPDATE api_keys SET allowed_workflows = '["other"]' WHERE id = 'akey-a'`)
		},
		"delegate taken away":  func(f *scheduleFixture) { f.exec(`UPDATE api_keys SET delegate_disabled = 1 WHERE id = 'akey-a'`) },
		"tool list without it": func(f *scheduleFixture) { f.exec(`UPDATE api_keys SET allowed_tools = '["list"]' WHERE id = 'akey-a'`) },
		"key moved to memory":  func(f *scheduleFixture) { f.exec(`UPDATE api_keys SET project_id = 'memory-acme' WHERE id = 'akey-a'`) },
		"key moved to a broker": func(f *scheduleFixture) {
			f.exec(`UPDATE api_keys SET project_id = 'broker-other' WHERE id = 'akey-a'`)
		},
		"schedules switched off": func(f *scheduleFixture) { f.on = false },
	}
	for name, withdraw := range cases {
		t.Run(name, func(t *testing.T) {
			f := newScheduleFixture(t)
			id := f.propose(f.key("akey-a", nil), nil)
			f.approve(id)
			_, err := f.fire(id, "before")
			require.NoError(t, err)
			withdraw(f)
			_, err = f.fire(id, "after")
			require.ErrorIs(t, err, brokerschedule.ErrBlocked)
			assert.Equal(t, 1, f.scheduledTasks(), "it ran after the grant was withdrawn")
		})
	}
}

func TestSchedule1155_BlockedIsShownAndEndsWhenTheGrantReturns(t *testing.T) {
	f := newScheduleFixture(t)
	raw := f.key("akey-a", nil)
	id := f.propose(raw, nil)
	f.approve(id)
	f.exec(`UPDATE api_keys SET allowed_workflows = '["other"]' WHERE id = 'akey-a'`)
	v := f.list(raw)[id]
	assert.Equal(t, "blocked", v.State)
	assert.Contains(t, v.Reason, "may no longer run this workflow")
	assert.Nil(t, v.NextRun)
	f.exec(`UPDATE api_keys SET allowed_workflows = '["mail-digest"]' WHERE id = 'akey-a'`)
	assert.Equal(t, "active", f.list(raw)[id].State)
}

func TestSchedule1155_TheKeysCapRefusesARun(t *testing.T) {
	f := newScheduleFixture(t)
	id := f.propose(f.key("akey-a", nil), nil)
	f.approve(id)
	f.srv.llmUsageRepo = spendStub{spend: 5}
	f.exec(`UPDATE api_keys SET budget_cap_usd = 1 WHERE id = 'akey-a'`)
	_, err := f.fire(id, "a")
	require.ErrorIs(t, err, brokerschedule.ErrBudget)
	assert.Zero(t, f.scheduledTasks())
}

func TestSchedule1155_RefusedProposalsFileNothing(t *testing.T) {
	f := newScheduleFixture(t)
	raw := f.key("akey-a", nil)
	free := f.key("akey-free", func(k *persistence.APIKey) { k.AllowedWorkflows = nil })
	for name, c := range map[string]struct {
		key  string
		args map[string]any
		want string
	}{
		"not in the allowlist":  {f.key("akey-b", func(k *persistence.APIKey) { k.AllowedWorkflows = []string{"other"} }), nil, "may no longer run this workflow"},
		"unknown workflow":      {free, map[string]any{"workflow": "nope"}, "SCHEDULE_REFUSED"},
		"not a broker workflow": {free, map[string]any{"workflow": "wf-plain"}, "SCHEDULE_REFUSED"},
		"more than hourly":      {raw, map[string]any{"cron": "*/30 * * * *"}, "at most hourly"},
		"a shortcut":            {raw, map[string]any{"cron": "@daily"}, "5-field"},
		"a zone":                {raw, map[string]any{"timezone": "Mars/Olympus"}, "IANA"},
		"missing input":         {raw, map[string]any{"inputs": map[string]any{}}, "since"},
		"unknown input":         {raw, map[string]any{"inputs": map[string]any{"since": "2026-12-01T00:00:00Z", "x": 1}}, "SCHEDULE_REFUSED"},
		"large inputs":          {raw, map[string]any{"inputs": map[string]any{"since": strings.Repeat("x", 2100)}}, "2048"},
		"an end in the past":    {raw, map[string]any{"until": "2020-01-01T00:00:00Z"}, "future"},
		"a private url":         {raw, map[string]any{"notify": map[string]any{"url": "http://127.0.0.1/x"}}, "SCHEDULE_INVALID"},
		"a token":               {raw, map[string]any{"notify": map[string]any{"url": "https://hooks.example/x", "token": "t"}}, "no token or credential"},
		"a credential":          {raw, map[string]any{"notify": map[string]any{"url": "https://hooks.example/x", "credential": "C"}}, "no token or credential"},
		"a secret input":        {raw, map[string]any{"inputs": map[string]any{"since": "2026-12-01T00:00:00Z", "topic": "ghp_" + strings.Repeat("a1B2", 9)}}, "credential"},
		"replacing nothing":     {raw, map[string]any{"replaces": "bks_absent"}, "SCHEDULE_NOT_FOUND"},
	} {
		t.Run(name, func(t *testing.T) {
			text, isErr := callTool(t, f.srv, c.key, "propose_schedule", proposal(c.args))
			assert.True(t, isErr, text)
			assert.Contains(t, text, c.want)
		})
	}
	pending, err := f.devices.ListPending(context.Background())
	require.NoError(t, err)
	assert.Empty(t, pending, "a refused proposal reached the phone")
}

func TestSchedule1155_OnlyAnOrdinaryBrokerKeyIsOffered(t *testing.T) {
	f := newScheduleFixture(t)
	offered := func(k *persistence.APIKey) (n int) {
		for _, d := range f.srv.companionToolsFor(k) {
			if companionScheduleTools[d.Name] {
				n++
			}
		}
		return n
	}
	broker := &persistence.APIKey{ID: "k", ProjectID: "broker-acme"}
	assert.Equal(t, 3, offered(broker))
	assert.Zero(t, offered(&persistence.APIKey{ID: "k", ProjectID: "memory-acme"}))
	assert.Zero(t, offered(&persistence.APIKey{ID: "k", ProjectID: "broker-acme", AgentAdmin: true, AgentNamespace: "x"}))
	assert.Zero(t, offered(&persistence.APIKey{ID: "k", ProjectID: "broker-acme", DelegateDisabled: true}))
	assert.True(t, f.srv.featureFlags()["companion-schedules"])
	f.on = false
	assert.Zero(t, offered(broker), "offered where nothing runs them")
	assert.False(t, f.srv.featureFlags()["companion-schedules"])
	text, isErr := callTool(t, f.srv, f.key("akey-a", nil), "propose_schedule", proposal(nil))
	assert.True(t, isErr)
	assert.Contains(t, text, "SCHEDULE_UNAVAILABLE")
	f.srv.keySchedules = nil // a daemon that does not wire them
	assert.Zero(t, offered(broker))
}

func TestSchedule1155_ReplacingKeepsTheOldOneUntilApproval(t *testing.T) {
	f := newScheduleFixture(t)
	raw := f.key("akey-a", nil)
	old := f.propose(raw, nil)
	f.approve(old)
	next := f.propose(raw, map[string]any{"cron": "0 * * * *", "replaces": old})
	_, err := f.fire(old, "a")
	require.NoError(t, err, "the approved schedule stopped before its replacement was approved")
	_, err = f.fire(next, "a")
	require.ErrorIs(t, err, brokerschedule.ErrBlocked, "a wider schedule ran without approval")
	f.approve(next)
	_, err = f.fire(old, "b")
	require.ErrorIs(t, err, brokerschedule.ErrBlocked)
	_, err = f.fire(next, "b")
	require.NoError(t, err)
	views := f.list(raw)
	assert.Equal(t, "stopped", views[old].State)
	assert.Equal(t, "replaced by "+next, views[old].Reason)
	assert.Equal(t, old, views[next].Replaces)
}

func TestSchedule1155_RemoveStopsAtOnceAndWithdrawsAProposal(t *testing.T) {
	f := newScheduleFixture(t)
	ctx := context.Background()
	raw := f.key("akey-a", nil)
	id := f.propose(raw, nil)
	f.approve(id)
	text, isErr := callTool(t, f.srv, raw, "remove_schedule", map[string]any{"id": id})
	require.False(t, isErr, text)
	_, err := f.fire(id, "a")
	require.ErrorIs(t, err, brokerschedule.ErrBlocked)

	waiting := f.propose(raw, nil)
	text, isErr = callTool(t, f.srv, raw, "remove_schedule", map[string]any{"id": waiting})
	require.False(t, isErr, text)
	row, err := f.repo.Get(ctx, waiting)
	require.NoError(t, err)
	req, err := f.devices.Request(ctx, row.RequestID)
	require.NoError(t, err)
	assert.Equal(t, persistence.ApprovalWithdrawn, req.Status)
	assert.Equal(t, "stopped", f.list(raw)[waiting].State)
}

func TestSchedule1155_AnotherKeyCannotSeeStopOrReplaceIt(t *testing.T) {
	f := newScheduleFixture(t)
	id := f.propose(f.key("akey-a", nil), nil)
	f.approve(id)
	other := f.key("akey-b", nil)
	assert.Empty(t, f.list(other))
	text, isErr := callTool(t, f.srv, other, "remove_schedule", map[string]any{"id": id})
	assert.True(t, isErr)
	assert.Contains(t, text, "SCHEDULE_NOT_FOUND")
	text, isErr = callTool(t, f.srv, other, "propose_schedule", proposal(map[string]any{"replaces": id}))
	assert.True(t, isErr)
	assert.Contains(t, text, "SCHEDULE_NOT_FOUND")
	_, err := f.fire(id, "a")
	require.NoError(t, err)
}

func TestSchedule1155_WaitingProposalsAreCappedAndNeedAPhone(t *testing.T) {
	f := newScheduleFixture(t)
	raw := f.key("akey-a", nil)
	for range keyScheduleMaxPending {
		f.propose(raw, nil)
	}
	text, isErr := callTool(t, f.srv, raw, "propose_schedule", proposal(nil))
	assert.True(t, isErr)
	assert.Contains(t, text, "SCHEDULE_LIMIT")
	assert.Len(t, f.list(raw), keyScheduleMaxPending, "a refused proposal left a row")

	f.exec(`DELETE FROM approver_devices`)
	text, isErr = callTool(t, f.srv, f.key("akey-b", nil), "propose_schedule", proposal(nil))
	assert.True(t, isErr)
	assert.Contains(t, text, "SCHEDULE_NO_APPROVER")
}

func TestSchedule1155_AnEndedScheduleSaysSo(t *testing.T) {
	f := newScheduleFixture(t)
	raw := f.key("akey-a", nil)
	id := f.propose(raw, map[string]any{"until": time.Now().Add(1200 * time.Millisecond).UTC().Format(time.RFC3339Nano)})
	f.approve(id)
	require.Eventually(t, func() bool { return f.list(raw)[id].State == "ended" }, 5*time.Second, 100*time.Millisecond)
}

// list_schedules promises that list {task_type: <schedule id>} finds the runs.
// Found by a document reader before the merge: list looked at delegated tasks
// only and answered nothing.
func TestSchedule1155_ListFindsTheRunsOfASchedule(t *testing.T) {
	f := newScheduleFixture(t)
	raw := f.key("akey-a", nil)
	id := f.propose(raw, nil)
	f.approve(id)
	run, err := f.fire(id, "a")
	require.NoError(t, err)
	text, isErr := callTool(t, f.srv, raw, "delegate", map[string]any{"workflow": "mail-digest", "task_type": id,
		"inputs": map[string]any{"since": "2026-12-25T00:00:00Z"}})
	require.False(t, isErr, text)
	var own struct {
		TaskID string `json:"task_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &own))
	require.NotEmpty(t, own.TaskID)

	text, isErr = callTool(t, f.srv, raw, "list", map[string]any{"task_type": id})
	require.False(t, isErr, text)
	assert.Contains(t, text, run)
	assert.Contains(t, text, own.TaskID, "an empty answer means no such task (GitHub #1110)")

	text, isErr = callTool(t, f.srv, f.key("akey-b", nil), "list", map[string]any{"task_type": id})
	require.False(t, isErr, text)
	assert.NotContains(t, text, run, "another key sees the run")
}
