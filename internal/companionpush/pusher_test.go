package companionpush

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
)

// fakeOutbox is an in-memory outbox: task and action rows with their
// current state and pushed_state.
type fakeOutbox struct {
	mu      sync.Mutex
	tasks   map[string]*persistence.TaskPushDue
	actions map[string]*persistence.ActionPushDue
	// onDue runs after each scan, before the loop sends: a transition landing
	// between scan and compare-and-set.
	onDue func()
	// clears counts ClearResumedSteeringPushes calls; scans counts
	// DueTaskPushes calls, so a test can check the order.
	clears, scans, clearedAtScan int
}

// due mirrors the outbox queries: neither pushed nor abandoned (#1149).
func due(pushed *string, name string) bool {
	return pushed == nil || (*pushed != name && *pushed != persistence.PushAbandonedPrefix+name)
}

func dueName(d *persistence.TaskPushDue) string {
	if d.PushedName != "" {
		return d.PushedName
	}
	return d.State
}

func (f *fakeOutbox) ClearResumedSteeringPushes(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clears++
	return 0, nil
}

func (f *fakeOutbox) DueTaskPushes(context.Context, int) ([]persistence.TaskPushDue, error) {
	f.mu.Lock()
	f.scans++
	f.clearedAtScan = f.clears
	var out []persistence.TaskPushDue
	for _, d := range f.tasks {
		if due(d.PushedState, dueName(d)) {
			cp := *d
			out = append(out, cp)
		}
	}
	hook := f.onDue
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return out, nil
}

// ClearSteeringPush mirrors the outbox: a steering name, pushed or
// abandoned, is cleared for one task (#1150 B3-F4).
func (f *fakeOutbox) ClearSteeringPush(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d := f.tasks[id]; d != nil && d.PushedState != nil {
		name := strings.TrimPrefix(*d.PushedState, persistence.PushAbandonedPrefix)
		if name == "approval-required" || name == "input-required" || strings.HasPrefix(name, "input-required:") {
			d.PushedState = nil
		}
	}
	return nil
}

func (f *fakeOutbox) MarkTaskPushed(_ context.Context, id string, prev *string, state string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.tasks[id]
	if d == nil || !samePtr(d.PushedState, prev) {
		return false, nil
	}
	s := state
	d.PushedState = &s
	return true, nil
}

func (f *fakeOutbox) DueActionPushes(context.Context, int) ([]persistence.ActionPushDue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []persistence.ActionPushDue
	for _, d := range f.actions {
		if due(d.PushedState, d.State) {
			out = append(out, *d)
		}
	}
	return out, nil
}

func (f *fakeOutbox) MarkActionPushed(_ context.Context, id string, prev *string, state string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.actions[id]
	if d == nil || !samePtr(d.PushedState, prev) {
		return false, nil
	}
	s := state
	d.PushedState = &s
	return true, nil
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

type receiver struct {
	mu     sync.Mutex
	bodies []map[string]any
	auth   []string
	status int
}

func (r *receiver) handler(w http.ResponseWriter, req *http.Request) {
	b, _ := io.ReadAll(req.Body)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	r.mu.Lock()
	r.bodies = append(r.bodies, m)
	r.auth = append(r.auth, req.Header.Get("Authorization"))
	status := r.status
	r.mu.Unlock()
	if status == 0 {
		status = http.StatusNoContent
	}
	w.WriteHeader(status)
}

func (r *receiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.bodies)
}

func testPusher(t *testing.T, ob *fakeOutbox, allowed map[string][]netip.Prefix) *Pusher {
	t.Helper()
	p := New(Config{
		Outbox: ob,
		Allowed: func(projectID string) []netip.Prefix {
			return allowed[projectID]
		},
		Logger: zerolog.Nop(),
	})
	// httptest listens on loopback; stand it in for a LAN range the
	// project lists, so the loop's per-item allowlist is what decides.
	p.client.reach = func(a netip.Addr, al []netip.Prefix) bool {
		for _, pfx := range al {
			if pfx.Contains(a.Unmap()) {
				return true
			}
		}
		return false
	}
	return p
}

var loopAllowed = map[string][]netip.Prefix{"proj": {netip.MustParsePrefix("127.0.0.0/8")}}

func TestPass_TaskPushedOnceWithTokenAndClosedBody(t *testing.T) {
	rx := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"t1": {TaskID: "t1", ProjectID: "proj", State: "COMPLETED", URL: srv.URL, Token: "tok"},
	}}
	p := testPusher(t, ob, loopAllowed)
	p.Pass(context.Background())
	p.Pass(context.Background())
	if rx.count() != 1 {
		t.Fatalf("pushes = %d, want 1", rx.count())
	}
	if got := rx.bodies[0]; len(got) != 2 || got["task_id"] != "t1" || got["state"] != "COMPLETED" {
		t.Fatalf("body = %v, want exactly task_id and state", got)
	}
	if rx.auth[0] != "Bearer tok" {
		t.Fatalf("Authorization = %q", rx.auth[0])
	}
}

// review-20260930-5e5d F4: the allowlist is the task's project's, built per
// item; another project's task to the same address is refused.
func TestPass_AllowlistIsPerItemProject(t *testing.T) {
	rx := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"ok":    {TaskID: "ok", ProjectID: "proj", State: "FAILED", URL: srv.URL},
		"other": {TaskID: "other", ProjectID: "elsewhere", State: "FAILED", URL: srv.URL},
	}}
	p := testPusher(t, ob, loopAllowed)
	p.Pass(context.Background())
	if rx.count() != 1 || rx.bodies[0]["task_id"] != "ok" {
		t.Fatalf("delivered = %v, want only the allowed project's task", rx.bodies)
	}
	if ob.tasks["other"].PushedState != nil {
		t.Fatal("a refused push must not be marked delivered")
	}
}

func TestPass_ActionsCarryIdsAndFrontStateOnly(t *testing.T) {
	rx := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{actions: map[string]*persistence.ActionPushDue{
		"a1": {TaskID: "t1", ProjectID: "proj", ActionID: "a1", Action: "send_reply", State: "pending_approval", URL: srv.URL},
		"a2": {TaskID: "t2", ProjectID: "proj", ActionID: "a2", Action: "send_reply", State: "executed"}, // no config
	}}
	p := testPusher(t, ob, loopAllowed)
	p.Pass(context.Background())
	if rx.count() != 1 {
		t.Fatalf("pushes = %d, want 1", rx.count())
	}
	b := rx.bodies[0]
	if len(b) != 4 || b["task_id"] != "t1" || b["action_id"] != "a1" || b["action"] != "send_reply" || b["state"] != "pending_approval" {
		t.Fatalf("body = %v", b)
	}
	if ob.actions["a2"].PushedState == nil || *ob.actions["a2"].PushedState != "executed" {
		t.Fatal("an action without a config must be marked without sending")
	}
}

// review-20260930-5e5d F5: a transition landing between the scan and the
// compare-and-set is pushed on the next pass, and pushed_state ends at the
// latest state.
func TestPass_TransitionDuringAPassIsPushedNext(t *testing.T) {
	rx := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"t1": {TaskID: "t1", ProjectID: "proj", State: "FAILED", URL: srv.URL},
	}}
	once := sync.Once{}
	ob.onDue = func() {
		once.Do(func() {
			ob.mu.Lock()
			ob.tasks["t1"].State = "CANCELLED" // a retried task changed state after the scan
			ob.mu.Unlock()
		})
	}
	p := testPusher(t, ob, loopAllowed)
	p.Pass(context.Background())
	p.Pass(context.Background())
	if rx.count() != 2 || rx.bodies[0]["state"] != "FAILED" || rx.bodies[1]["state"] != "CANCELLED" {
		t.Fatalf("pushes = %v, want FAILED then CANCELLED", rx.bodies)
	}
	if got := *ob.tasks["t1"].PushedState; got != "CANCELLED" {
		t.Fatalf("pushed_state = %s", got)
	}
}

// A nil pusher (a daemon wired before its pusher is built) ignores a park
// notification, as its Kick does; the #1150 B3-F4 change first panicked here
// (caught by the full gate's TestCombinedSteeringNotifier1114).
func TestNotifySteeringRequired_NilPusherIsANoOp_1150(_ *testing.T) {
	var p *Pusher
	p.NotifySteeringRequired(context.Background(), &persistence.Task{ID: "t"}, "AWAITING_INPUT")
}

// GitHub #1150 B3-F4 (found at review, the 2026.12.4 audit; observed at the
// companion client): a task that resumes and parks again on the same name
// between two passes was pushed once. The park notification now makes the
// next pass clear the stored name, so the second park is pushed.
func TestPass_ReParkBetweenPassesIsPushedAgain_1150(t *testing.T) {
	rx := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"t1": {TaskID: "t1", ProjectID: "proj", State: "approval-required", PushedName: "approval-required", URL: srv.URL},
	}}
	p := testPusher(t, ob, loopAllowed)
	task := &persistence.Task{ID: "t1"}
	p.NotifySteeringRequired(context.Background(), task, "AWAITING_APPROVAL")
	p.Pass(context.Background())
	// The task resumes and parks again before any pass runs: the row still
	// reads approval-required, so the old code saw nothing due.
	p.NotifySteeringRequired(context.Background(), task, "AWAITING_APPROVAL")
	p.Pass(context.Background())
	if rx.count() != 2 {
		t.Fatalf("pushes = %d, want 2 (one per park)", rx.count())
	}
}

// review-20260930-5e5d F5: an item failing 10 passes is abandoned (counted,
// no more attempts); a new pusher (a restart) tries it again.
// GitHub #1149 (found at production on the reference host, 2026-12-16):
// the give-up was kept in memory, so every restart retried a dead target 10
// more times for up to 7 days. It is now written to the row, a restarted
// pusher sends nothing for it, and a later state is pushed again.
func TestPass_AbandonsAfterTenPassesAndStaysAbandonedAcrossARestart_1149(t *testing.T) {
	rx := &receiver{status: http.StatusServiceUnavailable}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"t1": {TaskID: "t1", ProjectID: "proj", State: "FAILED", URL: srv.URL},
	}}
	p := testPusher(t, ob, loopAllowed)
	var abandoned int
	p.cfg.OnResult = func(_, result string) {
		if result == "abandoned" {
			abandoned++
		}
	}
	for i := 0; i < 12; i++ {
		p.Pass(context.Background())
	}
	if abandoned != 1 {
		t.Fatalf("abandoned = %d, want 1", abandoned)
	}
	sent := rx.count()
	if sent != 20 { // 10 passes x 2 attempts
		t.Fatalf("POSTs = %d, want 20 (10 passes, two attempts each)", sent)
	}
	if got := ob.tasks["t1"].PushedState; got == nil || *got != "abandoned:FAILED" {
		t.Fatalf("the give-up must be written to the row, got %v", got)
	}
	testPusher(t, ob, loopAllowed).Pass(context.Background())
	if rx.count() != sent {
		t.Fatal("a restarted pusher must not retry an abandoned push")
	}
	ob.mu.Lock()
	ob.tasks["t1"].State = "COMPLETED" // a later state is a new name
	ob.mu.Unlock()
	testPusher(t, ob, loopAllowed).Pass(context.Background())
	if rx.count() != sent+2 {
		t.Fatal("a later state of an abandoned task must be pushed again")
	}
}

// Two nodes reaching 10 passes on one row count the give-up once: only the
// node whose compare-and-set wins counts it (#1149, review bcf0 F4).
func TestPass_AbandonCountedOnlyByTheNodeThatRecordsIt_1149(t *testing.T) {
	rx := &receiver{status: http.StatusServiceUnavailable}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"t1": {TaskID: "t1", ProjectID: "proj", State: "FAILED", URL: srv.URL},
	}}
	var abandoned int
	nodes := []*Pusher{testPusher(t, ob, loopAllowed), testPusher(t, ob, loopAllowed)}
	for _, p := range nodes {
		p.cfg.OnResult = func(_, result string) {
			if result == "abandoned" {
				abandoned++
			}
		}
	}
	// Both nodes read the row in the same pass, so both hold the old value
	// when they reach 10 passes; the second compare-and-set loses.
	ob.onDue = nil
	for i := 0; i < 9; i++ {
		nodes[0].Pass(context.Background())
		nodes[1].Pass(context.Background())
	}
	due, _ := ob.DueTaskPushes(context.Background(), 10)
	if len(due) != 1 {
		t.Fatalf("due before the 10th pass: %d", len(due))
	}
	for _, p := range nodes {
		p.deliver(context.Background(), "task", "t1", "proj", "FAILED", srv.URL, "", []byte(`{}`), func(state string) (bool, error) {
			return ob.MarkTaskPushed(context.Background(), "t1", due[0].PushedState, state)
		})
	}
	if abandoned != 1 {
		t.Fatalf("abandoned counted %d times across two nodes, want 1", abandoned)
	}
}

// review-20260930-5e5d F5: the completion observer only kicks, and a kick
// never blocks, even when the loop is not draining.
func TestKickNeverBlocks(t *testing.T) {
	p := New(Config{Outbox: &fakeOutbox{}, Logger: zerolog.Nop()})
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			p.NotifyTaskCompleted(context.Background(), &persistence.Task{ID: "t"}, true, "")
			p.Kick()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a kick blocked")
	}
	var nilP *Pusher
	nilP.Kick()
}

func TestRun_PassesOnKick(t *testing.T) {
	rx := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{}}
	p := testPusher(t, ob, loopAllowed)
	p.cfg.Interval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	ob.mu.Lock()
	ob.tasks["t1"] = &persistence.TaskPushDue{TaskID: "t1", ProjectID: "proj", State: "COMPLETED", URL: srv.URL}
	ob.mu.Unlock()
	p.Kick()
	deadline := time.Now().Add(3 * time.Second)
	for rx.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if rx.count() != 1 {
		t.Fatalf("pushes after kick = %d", rx.count())
	}
}

// review-20260930-dcfc: a pusher built without an outbox does nothing
// rather than crash on its first pass.
func TestPass_NoOutboxIsANoOp(_ *testing.T) {
	New(Config{Logger: zerolog.Nop()}).Pass(context.Background())
	var nilP *Pusher
	nilP.Pass(context.Background())
}

// GitHub #1114 part 1 (push design, amendment 2026-12-15): a question's body
// says input-required and carries its checkpoint_id; what is recorded is the
// per-question name; and the resumed rows are cleared before every scan.
func TestPass1114_QuestionBodyAndRecordedName(t *testing.T) {
	rx := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"t1": {TaskID: "t1", ProjectID: "proj", State: "input-required", PushedName: "input-required:q1", CheckpointID: "q1", URL: srv.URL},
		"t2": {TaskID: "t2", ProjectID: "proj", State: "approval-required", PushedName: "approval-required", URL: srv.URL},
	}}
	p := testPusher(t, ob, loopAllowed)
	p.Pass(context.Background())
	p.Pass(context.Background())
	if rx.count() != 2 {
		t.Fatalf("pushes = %d, want 2 (one each)", rx.count())
	}
	byTask := map[string]map[string]any{}
	for _, b := range rx.bodies {
		byTask[b["task_id"].(string)] = b
	}
	if b := byTask["t1"]; len(b) != 3 || b["state"] != "input-required" || b["checkpoint_id"] != "q1" {
		t.Fatalf("question body = %v, want task_id, state input-required, checkpoint_id q1", b)
	}
	if b := byTask["t2"]; len(b) != 2 || b["state"] != "approval-required" {
		t.Fatalf("approval body = %v, want task_id and state approval-required, no checkpoint_id", b)
	}
	if got := ob.tasks["t1"].PushedState; got == nil || *got != "input-required:q1" {
		t.Fatalf("recorded = %v, want the per-question name", got)
	}
	if ob.clears != 2 || ob.clearedAtScan != 2 {
		t.Fatalf("clears = %d (at last scan %d), want one before each of 2 scans", ob.clears, ob.clearedAtScan)
	}
}

// Two questions of one task keep separate retry counts: an abandoned first
// question does not stop the second.
func TestPass1114_EachQuestionHasItsOwnRetryCount(t *testing.T) {
	rx := &receiver{status: http.StatusServiceUnavailable}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"t1": {TaskID: "t1", ProjectID: "proj", State: "input-required", PushedName: "input-required:q1", CheckpointID: "q1", URL: srv.URL},
	}}
	p := testPusher(t, ob, loopAllowed)
	for i := 0; i < 12; i++ {
		p.Pass(context.Background())
	}
	sent := rx.count()
	ob.mu.Lock()
	ob.tasks["t1"].PushedName, ob.tasks["t1"].CheckpointID = "input-required:q2", "q2"
	ob.mu.Unlock()
	p.Pass(context.Background())
	if rx.count() != sent+2 {
		t.Fatalf("POSTs after the second question = %d, want %d: it has its own count", rx.count(), sent+2)
	}
}

// The pusher is a steering sink that only kicks: the steering mux calls it
// inline on the executor's goroutine, so it must return at once even with
// the kick channel full.
func TestNotifySteeringRequired1114_OnlyKicksAndNeverBlocks(t *testing.T) {
	p := New(Config{Outbox: &fakeOutbox{}, Logger: zerolog.Nop()})
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			p.NotifySteeringRequired(context.Background(), &persistence.Task{ID: "t"}, "AWAITING_INPUT")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("NotifySteeringRequired blocked")
	}
	select {
	case <-p.kick:
	default:
		t.Fatal("NotifySteeringRequired did not kick")
	}
	var nilP *Pusher
	nilP.NotifySteeringRequired(context.Background(), nil, "")
}

// GitHub #1114 part 3 (push design, amendment 2026-12-15, change 4): a
// scheduled run's body names its schedule; a companion task's never does,
// even when its row carries a workflow id.
func TestPass1114p3_AScheduledRunNamesItsSchedule(t *testing.T) {
	rx := &receiver{}
	srv := httptest.NewServer(http.HandlerFunc(rx.handler))
	defer srv.Close()
	ob := &fakeOutbox{tasks: map[string]*persistence.TaskPushDue{
		"s1": {TaskID: "s1", ProjectID: "proj", State: "COMPLETED", PushedName: "COMPLETED", URL: srv.URL, Source: "SCHEDULED", WorkflowID: "ns--p--digest"},
		"c1": {TaskID: "c1", ProjectID: "proj", State: "COMPLETED", PushedName: "COMPLETED", URL: srv.URL, Source: "COMPANION", WorkflowID: "ns--p--digest"},
	}}
	testPusher(t, ob, loopAllowed).Pass(context.Background())
	byTask := map[string]map[string]any{}
	for _, b := range rx.bodies {
		byTask[b["task_id"].(string)] = b
	}
	if b := byTask["s1"]; b["schedule"] != "ns--p--digest" || len(b) != 3 {
		t.Fatalf("scheduled body = %v", b)
	}
	if b := byTask["c1"]; b["schedule"] != nil || len(b) != 2 {
		t.Fatalf("companion body = %v", b)
	}
}
