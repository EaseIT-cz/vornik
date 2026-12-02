package brokeractions

// GitHub #965 (github-app-channel design, "Phase 2b", "What changes in the
// worker" and round 9 requirement 1): a row whose Tool has a daemon-side
// executor goes to it, never to Caller; the broker-write declaration check
// does not apply to it and the executor's own gate does; broker.writes and
// the args hash still apply; the outcome goes through classify.

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

type fakeExecutor struct {
	calls   int
	refuse  string // a recheck reason code; "" passes
	err     error
	isErr   bool
	block   bool
	gotTool string
}

func (e *fakeExecutor) Recheck(*persistence.BrokerAction) (string, string) {
	if e.refuse != "" {
		return e.refuse, "close_batches_enabled is off"
	}
	return "", ""
}

func (e *fakeExecutor) Execute(ctx context.Context, a *persistence.BrokerAction) (string, bool, error) {
	e.calls++
	e.gotTool = a.Tool
	if e.block {
		<-ctx.Done()
		return "", false, ctx.Err()
	}
	return "closed", e.isErr, e.err
}

func daemonRow(t *testing.T) *persistence.BrokerAction {
	row := approvedRow(t, `{"issue":5}`)
	row.Tool = "forge.close_issue"
	return row
}

func TestExecutorDispatch965_DaemonToolNeverReachesCaller(t *testing.T) {
	repo := &fakeRepo{rows: map[string]*persistence.BrokerAction{"act-1": daemonRow(t)}}
	caller := &fakeCaller{}
	ex := &fakeExecutor{}
	w := newWorker(repo, caller)
	w.cfg.Executors = map[string]Executor{"forge.close_issue": ex}
	declared := 0
	w.cfg.ToolDeclared = func(string, string) error { declared++; return errors.New("not a broker_write tool") }
	w.Execute(context.Background(), "act-1")
	if len(caller.calls) != 0 || ex.calls != 1 || ex.gotTool != "forge.close_issue" {
		t.Fatalf("caller %v, executor %d", caller.calls, ex.calls)
	}
	if declared != 0 {
		t.Fatal("the broker-write declaration check does not apply to a daemon tool")
	}
	if got := repo.rows["act-1"]; got.Status != persistence.BrokerActionExecuted {
		t.Fatalf("row %s/%s", got.Status, got.OutcomeClass)
	}
}

func TestExecutorDispatch965_GatesStillApply(t *testing.T) {
	cases := map[string]struct {
		mut  func(w *Worker, ex *fakeExecutor, a *persistence.BrokerAction)
		code string
	}{
		"broker.writes off": {func(w *Worker, _ *fakeExecutor, _ *persistence.BrokerAction) {
			w.cfg.WritesOn = func() bool { return false }
		}, RefusedWritesOff},
		"executor gate refuses":   {func(_ *Worker, ex *fakeExecutor, _ *persistence.BrokerAction) { ex.refuse = RefusedCloseBatchesOff }, RefusedCloseBatchesOff},
		"args changed after hash": {func(_ *Worker, _ *fakeExecutor, a *persistence.BrokerAction) { a.ArgsJSON = []byte(`{"issue":6}`) }, RefusedArgsHashMismatch},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			row := daemonRow(t)
			repo := &fakeRepo{rows: map[string]*persistence.BrokerAction{"act-1": row}}
			ex := &fakeExecutor{}
			w := newWorker(repo, &fakeCaller{})
			w.cfg.Executors = map[string]Executor{"forge.close_issue": ex}
			var refused []string
			w.cfg.OnRefused = func(r string) { refused = append(refused, r) }
			tc.mut(w, ex, row)
			w.Execute(context.Background(), "act-1")
			if ex.calls != 0 {
				t.Fatal("nothing may be sent when a gate refuses")
			}
			got := repo.rows["act-1"]
			if got.Status != persistence.BrokerActionFailed || got.OutcomeClass != persistence.BrokerOutcomePreSendError || len(refused) != 1 || refused[0] != tc.code {
				t.Fatalf("row %s/%s, refused %v, want %s", got.Status, got.OutcomeClass, refused, tc.code)
			}
		})
	}
}

// The executor runs under the worker's timeout and its result goes through
// classify: a timed-out close is unknown, never retried.
func TestExecutorDispatch965_TimeoutIsUnknown(t *testing.T) {
	repo := &fakeRepo{rows: map[string]*persistence.BrokerAction{"act-1": daemonRow(t)}}
	ex := &fakeExecutor{block: true}
	w := newWorker(repo, &fakeCaller{})
	w.cfg.Executors = map[string]Executor{"forge.close_issue": ex}
	w.cfg.Timeout = 20_000_000 // 20 ms
	w.Execute(context.Background(), "act-1")
	if got := repo.rows["act-1"]; got.Status != persistence.BrokerActionUnknown || got.OutcomeClass != persistence.BrokerOutcomeTimeout {
		t.Fatalf("row %s/%s", got.Status, got.OutcomeClass)
	}
}

// An MCP row is untouched by the dispatch: it still goes to Caller and still
// needs its declaration.
func TestExecutorDispatch965_MCPRowsUnchanged(t *testing.T) {
	repo := &fakeRepo{rows: map[string]*persistence.BrokerAction{"act-1": approvedRow(t, `{}`)}}
	caller := &fakeCaller{text: "ok"}
	ex := &fakeExecutor{}
	w := newWorker(repo, caller)
	w.cfg.Executors = map[string]Executor{"forge.close_issue": ex}
	w.Execute(context.Background(), "act-1")
	if len(caller.calls) != 1 || ex.calls != 0 {
		t.Fatalf("caller %v, executor %d", caller.calls, ex.calls)
	}
}

// Review 18e9 F3: the delegate check accepts the daemon tool, so the worker
// keeps a backstop: a daemon-tool row with no executor registered is
// refused tool_undeclared and never reaches Caller.
func TestExecutorDispatch965_DaemonToolWithoutExecutorIsRefused(t *testing.T) {
	repo := &fakeRepo{rows: map[string]*persistence.BrokerAction{"act-1": daemonRow(t)}}
	caller := &fakeCaller{}
	w := newWorker(repo, caller)
	w.cfg.ToolDeclared = func(string, string) error { return nil } // as the delegate check now answers
	var refused []string
	w.cfg.OnRefused = func(r string) { refused = append(refused, r) }
	w.Execute(context.Background(), "act-1")
	if len(caller.calls) != 0 {
		t.Fatalf("a daemon-tool row must never reach Caller: %v", caller.calls)
	}
	if got := repo.rows["act-1"]; got.Status != persistence.BrokerActionFailed || len(refused) != 1 || refused[0] != RefusedToolUndeclared {
		t.Fatalf("row %s/%s refused %v", got.Status, got.OutcomeClass, refused)
	}
}
