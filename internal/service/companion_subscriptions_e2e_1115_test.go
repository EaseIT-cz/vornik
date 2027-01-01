package service

// GitHub #1115, the acceptance (event-subscriptions design, amendment
// 2026-12-16, section I, "Executor-e2e"). The real container: an agent
// admin key subscribes to approvals and its target is approved on the
// paired phone stand-in; define_workflow changes are approved, rejected and
// left to expire through the real approver device service; the real push
// loop (Run, with its NewestID poll and no kick from the event writers)
// delivers to an HTTP receiver. A key of another namespace, subscribed to
// approval and run, receives none of them, and a run event of the key's
// own project is never sent to a key that subscribed to approval only.
// Tested at executor-e2e: the daemon's push loop and approval services, not
// stand-ins.

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/companionsub"
	"vornik.io/vornik/internal/persistence"
)

// e2eWait bounds every wait on a push: the loop polls every 20 ms here, so
// a push that has not arrived in 10 s will not arrive.
const e2eWait = 10 * time.Second

// hookReceiver records every body POSTed to it and announces each one.
type hookReceiver struct {
	mu     sync.Mutex
	bodies []map[string]any
	got    chan map[string]any
}

func newHookReceiver() *hookReceiver { return &hookReceiver{got: make(chan map[string]any, 256)} }

func (r *hookReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var m map[string]any
	if err := json.NewDecoder(req.Body).Decode(&m); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	r.bodies = append(r.bodies, m)
	r.mu.Unlock()
	r.got <- m
	w.WriteHeader(http.StatusNoContent)
}

func (r *hookReceiver) all() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]any(nil), r.bodies...)
}

// waitFor returns the first body (received before or during the wait) for
// which match holds, or fails after e2eWait.
func (r *hookReceiver) waitFor(t *testing.T, what string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(e2eWait)
	for {
		select {
		case m := <-r.got:
			if match(m) {
				return m
			}
		case <-deadline:
			t.Fatalf("no push %s within %s; received %v", what, e2eWait, r.all())
			return nil
		}
	}
}

func approvalPush(subject, state string) func(map[string]any) bool {
	return func(m map[string]any) bool {
		return m["kind"] == "approval" && m["subject_id"] == subject && m["state"] == state
	}
}

// subscribeApproved subscribes key to kinds at url and approves the target
// on the phone stand-in; the subscription is active after.
func subscribeApproved(t *testing.T, f *agentAdminFixture, subs *companionsub.Service, key *persistence.APIKey, url string, kinds []string) string {
	t.Helper()
	ctx := context.Background()
	res, err := subs.Subscribe(ctx, key, companionsub.Input{URL: url, Kinds: kinds})
	if err != nil || res.Effect != companionsub.EffectAwaiting || res.RequestID == "" {
		t.Fatalf("subscribe %s = %+v, %v", key.AgentNamespace, res, err)
	}
	row, err := f.c.repos.CompanionSubscriptions.GetByKey(ctx, key.ID)
	if err != nil || row.State != persistence.CompanionSubscriptionPendingApproval {
		t.Fatalf("before the phone decides: %+v, %v", row, err)
	}
	f.decideRequest(res.RequestID, true)
	row, err = f.c.repos.CompanionSubscriptions.GetByKey(ctx, key.ID)
	if err != nil || row.State != persistence.CompanionSubscriptionActive || row.URL != url {
		t.Fatalf("after the phone approved: %+v, %v", row, err)
	}
	return res.RequestID
}

func TestCompanionSubscriptionsE2E1115_ApprovalPushesReachOnlyTheSubscriber(t *testing.T) {
	f, subs := subscriptionFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The keys are stored: the push loop reads each subscription's key and
	// skips one that no longer authenticates.
	now := time.Now().UTC()
	f.key.KeyHash, f.key.KeyPrefix, f.key.Name, f.key.CreatedAt = "h-hermes", "sk-vornik-hermes--home.ab", "hermes", now
	other := &persistence.APIKey{ID: "akey_other", ProjectID: "other--home", Name: "other", KeyHash: "h-other",
		KeyPrefix: "sk-vornik-other--home.cd", ClientKind: "hermes", CreatedAt: now, AgentAdmin: true, AgentNamespace: "other"}
	for _, k := range []*persistence.APIKey{f.key, other} {
		if err := f.c.repos.APIKeys.Create(ctx, k); err != nil {
			t.Fatal(err)
		}
	}

	// Two receivers behind distinct public-looking names; the test dialer
	// routes each name to its httptest server (the reach guard refuses
	// loopback by design and has its own tests).
	mine, theirs := newHookReceiver(), newHookReceiver()
	mineSrv, theirsSrv := httptest.NewServer(mine), httptest.NewServer(theirs)
	defer mineSrv.Close()
	defer theirsSrv.Close()
	routes := map[string]string{
		"hooks.hermes.example:80": strings.TrimPrefix(mineSrv.URL, "http://"),
		"hooks.other.example:80":  strings.TrimPrefix(theirsSrv.URL, "http://"),
	}

	// The daemon's push loop, as newCompanionPusher builds it, with a short
	// event poll so a push arrives within the bounded waits below.
	phase := f.c.subscriptionPhase(companionpush.NewMetrics())
	if phase == nil {
		t.Fatal("the subscription phase is not wired in the fixture container")
	}
	phase.Poll = 20 * time.Millisecond
	go f.c.subscriptionElector.Run(ctx) // as startBrokerLoops does
	p := companionpush.New(companionpush.Config{Outbox: f.c.repos.CompanionPushOutbox, Subscriptions: phase, Logger: zerolog.Nop()})
	var dialer net.Dialer
	companionpush.DialForTest(p, func(ctx context.Context, network, addr string) (net.Conn, error) {
		to, ok := routes[addr]
		if !ok {
			t.Errorf("the push loop dialled %s, which no subscription names", addr)
			to = "127.0.0.1:1"
		}
		return dialer.DialContext(ctx, network, to)
	})
	f.c.companionPusher = p // the subscription service's kick reaches it
	loopDone := make(chan struct{})
	go func() { defer close(loopDone); p.Run(ctx) }()
	defer func() { cancel(); <-loopDone }()

	// 1. Each key subscribes; the phone approves each target.
	subscribeApproved(t, f, subs, f.key, "http://hooks.hermes.example/hook", []string{"approval"})
	otherSubReq := subscribeApproved(t, f, subs, other, "http://hooks.other.example/hook", []string{"approval", "run"})

	egress := json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"total":{"type":"number"}}}`)
	if res := f.do(agentadmin.VerbCreateProject, agentadmin.CreateProjectInput{Slug: "finance", Purpose: "Monthly finance"}); res.Effect != agentadmin.EffectApplied {
		t.Fatalf("create_project: %+v", res)
	}
	define := func(slug string) agentadmin.Result {
		t.Helper()
		res := f.do(agentadmin.VerbDefineWorkflow, agentadmin.DefineWorkflowInput{Project: "finance", Slug: slug,
			Steps: []agentadmin.StepInput{{Name: "sum", Role: "worker", Instructions: "Sum the month."}}, Egress: egress})
		if res.Effect != agentadmin.EffectAwaiting || res.RequestID == "" || !strings.HasSuffix(res.ApprovalURL, "/"+res.RequestID) {
			t.Fatalf("define_workflow %s: %+v", slug, res)
		}
		return res
	}
	hermesSubjects := map[string]bool{}

	// 2. A widening define_workflow approved on the phone: an approved push
	// whose subject is the request id the verb answered.
	approved := define("spend")
	hermesSubjects[approved.RequestID] = true
	f.decideRequest(approved.RequestID, true)
	if f.c.Registry.GetWorkflow("hermes--finance--spend") == nil {
		t.Fatal("the approved workflow did not load")
	}
	got := mine.waitFor(t, "approved for "+approved.RequestID, approvalPush(approved.RequestID, "approved"))
	if id, ok := got["event_id"].(float64); !ok || id <= 0 {
		t.Fatalf("approved push carries no event_id: %v", got)
	}
	if _, ok := got["project_id"]; ok {
		t.Fatalf("an approval push names a project: %v", got)
	}

	// 3a. A second define_workflow rejected: a rejected push.
	rejected := define("spend-two")
	hermesSubjects[rejected.RequestID] = true
	f.decideRequest(rejected.RequestID, false)
	mine.waitFor(t, "rejected for "+rejected.RequestID, approvalPush(rejected.RequestID, "rejected"))

	// 5 (setup). A scheduled run of the key's own project ends: a run event
	// the key may see by reach but did not subscribe to. It is written
	// before the expiry, so the expired push below proves the loop read
	// past it.
	runTask := "task_e2e_1115_run"
	hermesSubjects[runTask] = true
	if err := f.c.repos.Tasks.Create(ctx, &persistence.Task{ID: runTask, ProjectID: "hermes--finance",
		CreationSource: persistence.TaskCreationSourceScheduled, Status: persistence.TaskStatusRunning, Payload: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.c.repos.Tasks.TransitionConditional(ctx, runTask, []persistence.TaskStatus{persistence.TaskStatusRunning},
		persistence.TaskStatusCompleted, persistence.TransitionOpts{}); err != nil || !ok {
		t.Fatalf("complete the scheduled run: %v %v", ok, err)
	}
	runEvents, err := f.c.repos.CompanionEvents.ReadAfter(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	sawRun := false
	for _, ev := range runEvents {
		sawRun = sawRun || (ev.Kind == "run" && ev.SubjectID == runTask && ev.ProjectID == "hermes--finance")
	}
	if !sawRun {
		t.Fatalf("the scheduled run wrote no run event; the never-sent check below would prove nothing: %+v", runEvents)
	}

	// 3b. A third define_workflow left to expire. Its TTL is made to have
	// passed (expires_at = created_at), then the approver's real tick runs:
	// no wall-clock wait.
	expiring := define("spend-three")
	hermesSubjects[expiring.RequestID] = true
	if _, err := f.c.DB.ExecContext(ctx, `UPDATE agent_approval_requests SET expires_at = created_at WHERE id = ?`, expiring.RequestID); err != nil {
		t.Fatal(err)
	}
	if err := f.c.approverDeviceService().Tick(ctx); err != nil {
		t.Fatalf("approver tick: %v", err)
	}
	if req, err := f.c.repos.ApproverDevices.GetRequest(ctx, expiring.RequestID); err != nil || req.Status != persistence.ApprovalExpired {
		t.Fatalf("the request did not expire: %+v, %v", req, err)
	}
	last := mine.waitFor(t, "expired for "+expiring.RequestID, approvalPush(expiring.RequestID, "expired"))
	lastID := int64(last["event_id"].(float64))

	// 5. The subscriber received approval pushes only: the run event before
	// the expiry was read and not sent.
	for _, m := range mine.all() {
		if m["kind"] != "approval" {
			t.Fatalf("a kind the key did not subscribe to was sent: %v", m)
		}
	}

	// 4. The other namespace's key, subscribed to approval and run, has been
	// served past every event above, and received none of them.
	deadline := time.Now().Add(e2eWait)
	for {
		row, err := f.c.repos.CompanionSubscriptions.GetByKey(ctx, other.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.Cursor >= lastID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the other key's cursor is %d, short of event %d after %s: the loop never examined the events", row.Cursor, lastID, e2eWait)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, m := range theirs.all() {
		if s, _ := m["subject_id"].(string); hermesSubjects[s] || s != otherSubReq {
			t.Fatalf("another namespace's key received %v", m)
		}
	}
}
