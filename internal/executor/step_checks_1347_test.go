package executor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/hallucination"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1347 (found at review): one kind of step returned before the
// step-outcome point, so none of its checks ran. These tests drive the step
// through Execute, as the daemon does. Until #1362 they compared warm with
// ephemeral containers.

// loggedAuditRepo lists what was logged, as the real repository does. The
// outcome comes from the agent's live stream in production; here every call
// succeeded.
type loggedAuditRepo struct{ stubAuditRepo }

func (r *loggedAuditRepo) Log(ctx context.Context, e *persistence.ToolAuditEntry) error {
	e.Outcome = outcomeOK
	return r.stubAuditRepo.Log(ctx, e)
}

func (r *loggedAuditRepo) List(context.Context, persistence.ToolAuditFilter) ([]*persistence.ToolAuditEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*persistence.ToolAuditEntry(nil), r.logged...), nil
}

// stepSetup is one swarm role, one step and one project around them.
type stepSetup struct {
	role    registry.SwarmRole
	step    registry.WorkflowStep
	project registry.Project
	broker  *registry.WorkflowBroker
	opts    []Option
}

type stepRun struct {
	rows   map[string]*persistence.ExecutionStepOutcome // by step id
	status persistence.TaskStatus
	result string // what the execution kept as its result
}

// runStep runs one task whose only step is s.
func runStep(t *testing.T, rt *MockRuntime, s stepSetup) stepRun {
	t.Helper()
	tr, er, outcomes := NewMockTaskRepo(), NewMockExecRepo(), newStubStepOutcomeRepo()
	opts := append([]Option{WithToolAuditRepository(&loggedAuditRepo{})}, s.opts...)
	s.role.Name, s.role.RuntimePolicy = "worker", "ephemeral"
	s.role.Runtime.Image = "test-image:latest"
	e := NewWithOptions(rt, er, NewMockArtifactRepo(), tr, nil, opts...)
	e.outcomeRepo = outcomes
	e.config.RetryDelay = 0
	e.config.ArtifactStoragePath = t.TempDir()
	s.step.Type, s.step.Role, s.step.OnSuccess = "agent", "worker", "done"
	wf := &registry.Workflow{ID: "wf", Entrypoint: "work", Broker: s.broker,
		Steps:     map[string]registry.WorkflowStep{"work": s.step},
		Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}}}
	s.project.ID, s.project.SwarmID, s.project.DefaultWorkflowID = "p1", "sw", wf.ID
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects:  map[string]*registry.Project{"p1": &s.project},
		swarms:    map[string]*registry.Swarm{"sw": {ID: "sw", Roles: []registry.SwarmRole{s.role}}},
		workflows: map[string]*registry.Workflow{wf.ID: wf},
	})
	tr.AddTask(&persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		CreatedAt: time.Now()})
	require.NoError(t, e.Execute("t1"))
	run := stepRun{rows: map[string]*persistence.ExecutionStepOutcome{}}
	require.Eventually(t, func() bool {
		got, _ := tr.Get(context.Background(), "t1")
		if got == nil || (got.Status != persistence.TaskStatusCompleted && got.Status != persistence.TaskStatusFailed) {
			return false
		}
		run.status = got.Status
		return true
	}, 20*time.Second, 10*time.Millisecond, "the task did not end")
	require.NoError(t, e.Shutdown(context.Background()))
	outcomes.mu.Lock()
	defer outcomes.mu.Unlock()
	for _, r := range outcomes.rows {
		run.rows[r.StepID] = r
	}
	er.mu.Lock()
	defer er.mu.Unlock()
	for _, x := range er.execs {
		run.result = string(x.Result)
	}
	return run
}

// agentWork is what an agent leaves behind: its result and its files under
// /app/workspace/artifacts/out.
type agentWork struct {
	result string
	files  map[string]string
}

func (w agentWork) runtime() *MockRuntime {
	rt := NewMockRuntime()
	rt.outputJSON, rt.artifactFiles = w.result, w.files
	return rt
}

// Each check of the step-outcome point: refused work fails the step and its
// row says why; work that meets the check passes.
func TestStep_EveryStepCheckRuns_1347(t *testing.T) {
	flag := func(text string, _ *hallucination.GroundingContext) []hallucination.Signal {
		if !strings.Contains(text, "invented") {
			return nil
		}
		return []hallucination.Signal{{Detector: "test", Severity: hallucination.SeverityHigh, ClaimType: "url", ClaimValue: "https://x.example"}}
	}
	done := `{"status":"COMPLETED","message":"done"}`
	cases := []struct {
		check     string // the participant's registered name
		setup     stepSetup
		bad, good agentWork
		want      string // part of the refusal
	}{
		{"output_file_contract", stepSetup{step: registry.WorkflowStep{RequireOutputGlob: "artifacts/out/report.md"}},
			agentWork{result: done}, agentWork{done, map[string]string{"report.md": "x"}}, "no file matching"},
		{"review_actions", stepSetup{step: registry.WorkflowStep{RequireOutputGlob: "artifacts/out/review.md", RequireReviewActions: true}},
			agentWork{done, map[string]string{"review.md": "It looks fine."}},
			agentWork{done, map[string]string{"review.md": "Verdict: GREEN\n\nNo action: ship.\n"}}, "schema violation:"},
		{"csv_files", stepSetup{step: registry.WorkflowStep{RequireCSV: []registry.WorkflowCSV{{File: "artifacts/out/list.csv", Columns: []string{"name", "page"}}}}},
			agentWork{done, map[string]string{"list.csv": "name,page\nA, Inc.,https://a.example\n"}},
			agentWork{done, map[string]string{"list.csv": "name,page\n\"A, Inc.\",https://a.example\n"}}, "line 2 has 3 fields, not 2"},
		{"broker_egress", stepSetup{broker: &registry.WorkflowBroker{Egress: registry.BrokerEgress{Output: "answer.json", Schema: map[string]any{"type": "object"}}}},
			agentWork{result: done}, agentWork{done, map[string]string{"answer.json": "{}"}}, "answer artifacts/out/answer.json was not written"},
		{"tool_contract", stepSetup{step: registry.WorkflowStep{RequireTools: []string{"jira_search"}}},
			agentWork{result: done}, agentWork{result: `{"status":"COMPLETED","message":"done","toolAudit":[{"tool":"jira_search","input":"{}","output":"3 issues"}]}`}, "jira_search"},
		{"plausibility", stepSetup{role: registry.SwarmRole{PlausibilityRules: []registry.PlausibilityRule{{Name: "why", When: map[string]any{"approved": false}, Require: []string{"feedback"}}}}},
			agentWork{result: `{"status":"COMPLETED","approved":false,"feedback":""}`}, agentWork{result: `{"status":"COMPLETED","approved":false,"feedback":"too long"}`}, "plausibility violation"},
		{"claimed_files", stepSetup{},
			agentWork{result: `{"status":"COMPLETED","produced_files":["artifacts/out/a.md"]}`},
			agentWork{`{"status":"COMPLETED","produced_files":["artifacts/out/a.md"]}`, map[string]string{"a.md": "x"}}, "verification failed"},
		{"role_claims", stepSetup{},
			agentWork{result: `{"status":"COMPLETED","testing":{"passed":true}}`},
			agentWork{result: `{"status":"COMPLETED","testing":{"passed":true},"toolAudit":[{"tool":"test_run","input":"{}","output":"{\"passed\":3}"}]}`}, "agent fabrication detected"},
		{"hallucination_detector", stepSetup{opts: []Option{WithHallucinationDetector(hallucination.New([]hallucination.Rule{flag})),
			WithHallucinationMetrics(hallucination.NewMetrics(prometheus.NewRegistry()))}},
			agentWork{result: `{"status":"COMPLETED","message":"an invented page"}`}, agentWork{result: done}, "hallucination detector found"},
		{"trading_floor", stepSetup{project: *tradingFloorProject("p1")},
			agentWork{result: `{"status":"COMPLETED","proposals":[{"symbol":"RSU-LOCKUP","intent":"close","action":"SELL","qty":9}]}`}, agentWork{result: done}, "RSU-LOCKUP"},
		{"outcome_verifiers", stepSetup{project: registry.Project{Trading: registry.ProjectTrading{Watchlist: []string{"AAPL"}},
			Verifiers: []map[string]any{{"type": "proposals_match_watchlist", "name": "watchlist"}}}},
			agentWork{result: `{"status":"COMPLETED","proposals":[{"symbol":"ZZZZ","intent":"open","action":"BUY"}]}`}, agentWork{result: done}, "ZZZZ"},
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.check] = true
		t.Run(tc.check, func(t *testing.T) {
			tc.setup.step.Retry.MaxAttempts = 1
			bad := runStep(t, tc.bad.runtime(), tc.setup)
			require.NotNil(t, bad.rows["work"])
			// The corrective retry is checked too: the broker check read the
			// step's exact id and let the retry pass (GitHub #1357).
			assert.Equal(t, persistence.TaskStatusFailed, bad.status)
			assert.Contains(t, bad.rows["work"].ErrorDetail, tc.want)
			assert.NotEmpty(t, bad.rows["work"].ErrorClass)

			good := runStep(t, tc.good.runtime(), tc.setup)
			assert.Equal(t, persistence.TaskStatusCompleted, good.status, "control: %s", good.rows["work"].ErrorDetail)
		})
	}
	// A participant added later needs a case here.
	for _, name := range (&Executor{}).stepOutcomePoint().Participants() {
		assert.True(t, covered[name], "no case for the check %q", name)
	}
}

// The trading floor also rewrites a result it accepts: a proposal below the
// floor is dropped. The step passes on the filtered result.
func TestStep_TradingFloorDropsAProposal_1347(t *testing.T) {
	w := agentWork{result: `{"status":"COMPLETED","proposals":[{"symbol":"NVO","intent":"open","action":"BUY","region":"us","scorecard":{"total":0},"regime":{"label":"RISK_ON","component_count":3}}]}`}
	got := runStep(t, w.runtime(), stepSetup{project: *tradingFloorProject("p1")})
	assert.Equal(t, persistence.TaskStatusCompleted, got.status)
	assert.Contains(t, got.result, `"has_proposals":false`)
	assert.NotContains(t, got.result, "NVO")
}
