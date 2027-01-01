package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1539: two daemons share one database. A node that started took over
// every running task, also those of a node that was alive and working, so each
// ran twice; and a node that woke up after its lease had ended wrote the
// outcome of its old run over the new one. TestClusterNode* in
// test/e2e/journeys shows both with two real daemons.

type fakeRunLeases struct {
	*MockTaskRepo
	mu    sync.Mutex
	taken []string
}

func (f *fakeRunLeases) TakeLease(_ context.Context, id, from, holder string, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.MockTaskRepo.mu.Lock()
	defer f.MockTaskRepo.mu.Unlock()
	t := f.tasks[id]
	if t == nil || leaseOf(t) != from {
		return "", persistence.ErrLeaseNotFound
	}
	f.taken = append(f.taken, id)
	lease := fmt.Sprintf("%s-%d", holder, len(f.taken))
	t.LeaseID, t.LeasedBy = &lease, &holder
	return lease, nil
}

func (f *fakeRunLeases) RenewLease(_ context.Context, id, lease string, _ int) error {
	f.MockTaskRepo.mu.Lock()
	defer f.MockTaskRepo.mu.Unlock()
	if t := f.tasks[id]; t == nil || leaseOf(t) != lease {
		return persistence.ErrLeaseNotFound
	}
	return nil
}

func (f *fakeRunLeases) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.taken)
}

// moveLease gives the task to another holder, as lease recovery and a new
// dispatch do.
func (f *fakeRunLeases) moveLease(id, lease, holder string) {
	f.MockTaskRepo.mu.Lock()
	defer f.MockTaskRepo.mu.Unlock()
	f.tasks[id].LeaseID, f.tasks[id].LeasedBy = &lease, &holder
}

func clusterNode(t *testing.T, seconds int, nodes map[string]time.Time) (*Executor, *MockExecRepo, *fakeRunLeases) {
	t.Helper()
	e, _, er, _, tr := setup()
	f := &fakeRunLeases{MockTaskRepo: tr}
	WithNode(f, Node{ID: "b", LeaseSeconds: seconds, Nodes: func(context.Context) (map[string]time.Time, error) {
		seen := map[string]time.Time{"b": time.Now()}
		for id, at := range nodes {
			seen[id] = at
		}
		return seen, nil
	}})(e)
	t.Cleanup(func() { e.lifetime(); e.cancel(); e.wg.Wait() })
	return e, er, f
}

func seedRun(t *testing.T, er *MockExecRepo, f *fakeRunLeases, holder string, status persistence.ExecutionStatus, reason string) *persistence.Execution {
	t.Helper()
	task := &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusRunning, Attempt: 1, MaxAttempts: 3, CreatedAt: time.Now()}
	if holder != "" {
		lease := "lease-of-" + holder
		task.LeaseID, task.LeasedBy = &lease, &holder
	}
	f.AddTask(task)
	state, err := json.Marshal(executionState{PausedReason: reason})
	if err != nil {
		t.Fatal(err)
	}
	run := &persistence.Execution{ID: "e1", TaskID: "t1", ProjectID: "p1", Status: status, StateSnapshot: state}
	if err := er.Create(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestRecover1539_LeavesTheRunOfALiveNode(t *testing.T) {
	for _, c := range []struct {
		name, holder string
		want         int
	}{{"held by a node of the cluster", "a", 0}, {"held by a node that is gone", "dead", 1}, {"held by nobody", "", 1}} {
		t.Run(c.name, func(t *testing.T) {
			e, er, f := clusterNode(t, 60, map[string]time.Time{"a": time.Now()})
			seedRun(t, er, f, c.holder, persistence.ExecutionStatusRunning, "")
			if err := e.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := f.count(); got != c.want {
				t.Errorf("Recover took %d leases, want %d", got, c.want)
			}
		})
	}
}

func TestRecover1539_TakesTheRunOfANodeThatStaysSilent(t *testing.T) {
	was := time.Now().Add(-time.Second)
	for _, c := range []struct {
		name string
		now  time.Time
		want int
	}{{"no heartbeat since", was, 1}, {"heard again", was.Add(15 * time.Second), 0}} {
		t.Run(c.name, func(t *testing.T) {
			e, er, f := clusterNode(t, 60, map[string]time.Time{"a": c.now})
			run := seedRun(t, er, f, "a", persistence.ExecutionStatusRunning, "")
			e.recoverSilent(e.lifetime(), map[string]time.Time{"a": was}, []*persistence.Execution{run}, 0)
			if got := f.count(); got != c.want {
				t.Errorf("took %d leases, want %d", got, c.want)
			}
		})
	}
}

func TestAdoptStopped1539(t *testing.T) {
	for _, c := range []struct {
		name, holder, reason string
		age                  time.Duration
		want                 int
	}{
		{"its node did not come back", "gone", PauseReasonShutdown, 10 * time.Minute, 1},
		{"its node is restarting", "gone", PauseReasonShutdown, 10 * time.Second, 0},
		{"a live node has it", "a", PauseReasonShutdown, 10 * time.Minute, 0},
		{"a person paused it", "gone", "operator", 10 * time.Minute, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, er, f := clusterNode(t, 60, map[string]time.Time{"a": time.Now()})
			run := seedRun(t, er, f, c.holder, persistence.ExecutionStatusPaused, c.reason)
			er.mu.Lock()
			for _, x := range er.execs {
				if x.ID == run.ID {
					x.UpdatedAt = time.Now().Add(-c.age)
				}
			}
			er.mu.Unlock()
			e.AdoptStopped(context.Background())
			if got := f.count(); got != c.want {
				t.Errorf("took %d leases, want %d", got, c.want)
			}
		})
	}
}

// Lease recovery queued the task of a silent node, and this node's own
// scheduler has leased it but not started it yet: the late look at the old run
// must not take the lease from that dispatch.
func TestRecover1539_LeavesATaskThatThisNodeHasJustLeased(t *testing.T) {
	t.Run("a silent node's run", func(t *testing.T) {
		e, er, f := clusterNode(t, 60, nil)
		run := seedRun(t, er, f, "b", persistence.ExecutionStatusRunning, "")
		e.recoverSilent(e.lifetime(), nil, []*persistence.Execution{run}, 0)
		if got := f.count(); got != 0 {
			t.Errorf("took %d leases from this node's dispatch", got)
		}
	})
	t.Run("a stopped node's run", func(t *testing.T) {
		e, er, f := clusterNode(t, 60, map[string]time.Time{"a": time.Now()})
		run := seedRun(t, er, f, "b", persistence.ExecutionStatusPaused, PauseReasonShutdown)
		er.mu.Lock()
		er.execs[run.ID].UpdatedAt = time.Now().Add(-10 * time.Minute)
		er.mu.Unlock()
		e.AdoptStopped(context.Background())
		if got := f.count(); got != 0 {
			t.Errorf("took %d leases from this node's dispatch", got)
		}
		if x, _ := er.Get(context.Background(), run.ID); x.Status != persistence.ExecutionStatusPaused {
			t.Errorf("the old run was set to %s", x.Status)
		}
	})
	t.Run("leased between the two reads", func(t *testing.T) {
		e, er, f := clusterNode(t, 60, nil)
		run := seedRun(t, er, f, "", persistence.ExecutionStatusRunning, "")
		reads := 0
		e.taskRepo = leasedAfterFirstRead{MockTaskRepo: f.MockTaskRepo, reads: &reads, lease: func() { f.moveLease("t1", "dispatch", "b") }}
		if err := e.recoverOne(e.lifetime(), run, nil); !errors.Is(err, errHeldElsewhere) {
			t.Errorf("recoverOne: %v, want errHeldElsewhere", err)
		}
		if got := f.count(); got != 0 {
			t.Errorf("took %d leases from this node's dispatch", got)
		}
	})
}

type leasedAfterFirstRead struct {
	*MockTaskRepo
	reads *int
	lease func()
}

func (r leasedAfterFirstRead) Get(ctx context.Context, id string) (*persistence.Task, error) {
	if *r.reads++; *r.reads == 2 {
		r.lease()
	}
	return r.MockTaskRepo.Get(ctx, id)
}

// A resumed run takes a lease; when another node gets the task, the run ends
// and neither its failure nor its release touches the row.
func TestRunLease1539_ALostRunWritesNothing(t *testing.T) {
	e, er, f := clusterNode(t, 1, nil)
	run := seedRun(t, er, f, "", persistence.ExecutionStatusRunning, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := &executionHandle{taskID: "t1", ctx: ctx, cancel: cancel, resumed: true, attempt: 1}
	e.mu.Lock()
	e.activeExecutions["t1"] = h
	e.mu.Unlock()
	go e.keepRunLease(ctx, h)
	waitFor1539(t, "the lease", func() bool { return f.count() == 1 })

	f.moveLease("t1", "lease-of-a", "a")
	waitFor1539(t, "the run to stop", func() bool { return ctx.Err() != nil })

	task, err := f.Get(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	e.handleFailure(context.Background(), task, run, context.Canceled)
	e.releaseRecoveredTask(h)
	after, err := f.Get(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != persistence.TaskStatusRunning || leaseOf(after) != "lease-of-a" || after.Attempt != 1 {
		t.Errorf("the other node's task is now %s, lease %q, attempt %d", after.Status, leaseOf(after), after.Attempt)
	}
}

// A task was cancelled on another node: the agent here went on to the end of
// its step, up to the step's whole time.
func TestCancel1539_OnAnotherNodeStopsTheRunHere(t *testing.T) {
	e, er, f := clusterNode(t, 60, nil)
	seedRun(t, er, f, "b", persistence.ExecutionStatusRunning, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.mu.Lock()
	e.activeExecutions["t1"] = &executionHandle{taskID: "t1", ctx: ctx, cancel: cancel}
	e.mu.Unlock()
	go e.watchCancels(e.lifetime(), 5*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("a running task was stopped")
	}
	if err := f.UpdateStatus(context.Background(), "t1", persistence.TaskStatusCancelled); err != nil {
		t.Fatal(err)
	}
	waitFor1539(t, "the run to stop", func() bool { return ctx.Err() != nil })
}

func waitFor1539(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("waited 10 s for %s", what)
		}
	}
}

// The cluster's nodes could not be read once: at the start every run in the
// database was taken for this node's, and at the second look every run it had
// left alone (review of the batch, 2026-12-27).
func TestRecover1539_NodesThatCannotBeReadAreNotGone(t *testing.T) {
	alive := func(at time.Time) func() (map[string]time.Time, error) {
		return func() (map[string]time.Time, error) { return map[string]time.Time{"b": at, "a": at}, nil }
	}
	broken := func() (map[string]time.Time, error) { return nil, errors.New("connection refused") }
	t0 := time.Now()
	t.Run("at the start", func(t *testing.T) {
		e, er, f := clusterNode(t, 60, nil)
		e.node.Nodes = func(context.Context) (map[string]time.Time, error) { return broken() }
		seedRun(t, er, f, "a", persistence.ExecutionStatusRunning, "")
		if err := e.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := f.count(); got != 0 {
			t.Errorf("took %d leases of a node it could not ask about", got)
		}
	})
	for _, c := range []struct {
		name  string
		looks []func() (map[string]time.Time, error)
		want  int
	}{
		{"then alive", []func() (map[string]time.Time, error){broken, alive(t0), broken, alive(t0.Add(time.Minute))}, 0},
		{"then silent", []func() (map[string]time.Time, error){broken, alive(t0), broken, alive(t0)}, 1},
	} {
		t.Run("at the later looks, "+c.name, func(t *testing.T) {
			e, er, f := clusterNode(t, 60, nil)
			look := 0
			e.node.Nodes = func(context.Context) (map[string]time.Time, error) {
				look++
				return c.looks[min(look, len(c.looks))-1]()
			}
			run := seedRun(t, er, f, "a", persistence.ExecutionStatusRunning, "")
			e.recoverSilent(e.lifetime(), e.otherNodes(context.Background()), []*persistence.Execution{run}, 0)
			if got := f.count(); got != c.want || look != len(c.looks) {
				t.Errorf("took %d leases after %d looks, want %d after %d", got, look, c.want, len(c.looks))
			}
		})
	}
}

// A resumed run waits for the lease that its earlier dispatch gives back. When
// another node keeps the task instead, the run is lost; it ran on without a
// lease and wrote its outcome over the other one's.
func TestRunLease1539_AResumedRunThatNeverGetsTheLeaseIsLost(t *testing.T) {
	e, er, f := clusterNode(t, 1, map[string]time.Time{"a": time.Now()})
	seedRun(t, er, f, "a", persistence.ExecutionStatusRunning, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handle := &executionHandle{taskID: "t1", projectID: "p1", cancel: cancel, ctx: ctx, attempt: 1}
	e.mu.Lock()
	e.activeExecutions["t1"] = handle
	e.mu.Unlock()
	go e.keepRunLease(ctx, handle)
	waitFor1539(t, "the run to be lost", func() bool { return e.runLost(context.Background(), "t1") })
}
