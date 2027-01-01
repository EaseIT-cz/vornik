package executor

// GitHub #1629: a refused step returned no result bytes, so the corrective
// retry never quoted the refused answer, and the check that skips a retry of a
// nearly full prompt never ran. The older tests hand the bytes in directly.
//
// Found at: executor-e2e (read in the code, seen in a run through the ladder).

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
	"vornik.io/vornik/internal/secrets"
)

const answer1629 = "I approve the three proposals: ALPHA for its price, BETA for its delivery time and GAMMA for its guarantee."

func runRefused1629(t *testing.T, step registry.WorkflowStep, keys []string, fallback string, outputs ...string) (*persistence.Task, []string) {
	t.Helper()
	return runRefusedAudited1629(t, nil, step, keys, fallback, outputs...)
}

func runRefusedAudited1629(t *testing.T, audit persistence.ToolAuditRepository, step registry.WorkflowStep, keys []string, fallback string, outputs ...string) (*persistence.Task, []string) {
	t.Helper()
	rt := NewMockRuntime()
	rt.outputJSONSequence = outputs
	rt.outputJSON = outputs[len(outputs)-1]
	var mu sync.Mutex
	var prompts []string
	rt.onStart = func(c *runtime.ContainerConfig) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := os.ReadFile(filepath.Join(c.InputDir, "task.json"))
		prompts = append(prompts, string(b))
	}
	tr := NewMockTaskRepo()
	e := NewWithOptions(rt, NewMockExecRepo(), NewMockArtifactRepo(), tr, nil)
	e.config.RetryDelay = 0
	det, err := secrets.NewMultiDetector(secrets.Config{})
	require.NoError(t, err)
	WithSecrets(det, nil)(e)
	if audit != nil {
		WithToolAuditRepository(audit)(e)
	}
	step.Type, step.Role, step.OnSuccess, step.OnFail = "agent", "officer", "done", "failed"
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"proj": {ID: "proj", SwarmID: "s1", DefaultWorkflowID: "wf"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{{
			Name: "officer", Model: "first", ModelFallback: fallback, RequiredOutputKeys: keys,
			Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"},
		}}}},
		workflows: map[string]*registry.Workflow{"wf": {
			ID: "wf", Entrypoint: "decide", Steps: map[string]registry.WorkflowStep{"decide": step},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}, "failed": {Status: "FAILED"}},
		}},
	})
	tr.AddTask(&persistence.Task{ID: "t-1629", ProjectID: "proj", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"taskType":"wf","context":{"prompt":"decide"}}`), CreatedAt: time.Now()})
	require.NoError(t, e.Execute("t-1629"))
	var task *persistence.Task
	require.Eventually(t, func() bool {
		task, _ = tr.Get(context.Background(), "t-1629")
		return task != nil && (task.Status == persistence.TaskStatusCompleted || task.Status == persistence.TaskStatusFailed)
	}, 5*time.Second, 10*time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	return task, prompts
}

const (
	usageFull1629 = `"usage":{"max_prompt_tokens_actual":97000,"context_size":110000,"max_tokens":10000}`
	usageLow1629  = `"usage":{"max_prompt_tokens_actual":20000,"context_size":110000,"max_tokens":10000}`
	good1629      = `{"status":"COMPLETED","message":"done","approved":["ALPHA"]}`
)

func TestRefusedAnswer1629_TheRetryQuotesIt(t *testing.T) {
	bad := `{"status":"COMPLETED","message":"` + answer1629 + `",` + usageLow1629 + `}`
	task, prompts := runRefused1629(t, registry.WorkflowStep{}, []string{"approved"}, "", bad, good1629)
	require.Equal(t, persistence.TaskStatusCompleted, task.Status)
	require.Len(t, prompts, 2)
	require.NotContains(t, prompts[0], "BETA")
	require.Contains(t, prompts[1], answer1629)
	require.Contains(t, prompts[1], "re-format it into the JSON shape above")
}

// The quote is the redacted copy: a key in the refused answer is not sent again.
func TestRefusedAnswer1629_TheQuoteHasNoSecret(t *testing.T) {
	const key = "AKIAQWERTYUIOPASDFGH"
	bad := `{"status":"COMPLETED","message":"` + answer1629 + ` The key is ` + key + `."}`
	_, prompts := runRefused1629(t, registry.WorkflowStep{}, []string{"approved"}, "", bad, good1629)
	require.Len(t, prompts, 2)
	require.Contains(t, prompts[1], answer1629)
	require.NotContains(t, prompts[1], key)
}

// The step-outcome point refuses this one, through the same exit.
func TestRefusedAnswer1629_AMissingFileIsNotAJSONProblem(t *testing.T) {
	bad := `{"status":"COMPLETED","message":"` + answer1629 + `"}`
	_, prompts := runRefused1629(t, registry.WorkflowStep{RequireOutputGlob: "artifacts/out/report.md"}, nil, "", bad)
	require.Len(t, prompts, 2)
	require.Contains(t, prompts[1], answer1629)
	require.Contains(t, prompts[1], "change only what was refused above")
	require.NotContains(t, prompts[1], "JSON shape above")
}

// A nearly full prompt is not sent again to the same model; the backup model,
// whose window may be larger, still gets its run.
func TestRefusedAnswer1629_ANearlyFullPromptIsNotSentAgain(t *testing.T) {
	bad := `{"status":"COMPLETED","message":"` + answer1629 + `",` + usageFull1629 + `}`
	task, prompts := runRefused1629(t, registry.WorkflowStep{}, []string{"approved"}, "", bad, good1629)
	require.Equal(t, persistence.TaskStatusFailed, task.Status)
	require.Len(t, prompts, 1)
	require.NotNil(t, task.LastError)
	require.Contains(t, *task.LastError, "cost-aware retry suppressed for shape retry")

	task, prompts = runRefused1629(t, registry.WorkflowStep{}, []string{"approved"}, "second", bad, good1629)
	require.Equal(t, persistence.TaskStatusCompleted, task.Status)
	require.Len(t, prompts, 2)
}

// A step that failed by itself hands nothing back: with a nearly full prompt
// the skipped repeat would end a timeout before the backup model gets its run.
func TestRefusedAnswer1629_ATimeoutStillReachesTheBackupModel(t *testing.T) {
	timedOut := `{"status":"FAILED","message":"PROVIDER_ERROR: request timed out",` + usageFull1629 + `}`
	step := registry.WorkflowStep{Retry: registry.WorkflowStepRetry{MaxAttempts: 2, InitialDelay: "1ms"}}
	task, prompts := runRefused1629(t, step, []string{"approved"}, "second", timedOut, timedOut, good1629)
	require.Equal(t, persistence.TaskStatusCompleted, task.Status)
	require.Len(t, prompts, 3, "two tries on the first model, one on the backup")
}

// rejectedOnce1677 is a tool audit in which the step's first try had its
// credential rejected and a later try had not.
type rejectedOnce1677 struct {
	persistence.ToolAuditRepository
}

func (rejectedOnce1677) List(_ context.Context, f persistence.ToolAuditFilter) ([]*persistence.ToolAuditEntry, error) {
	if f.StepID == nil || *f.StepID != "decide" {
		return nil, nil
	}
	return []*persistence.ToolAuditEntry{{ToolName: "mcp__mail__search", Outcome: "error", OutcomeClass: "auth"}}, nil
}

// GitHub #1677: the 95% rule for infrastructure retries. A failed step handed
// back no result until #1629, so the rule never ran. After #1629 this one
// refusal reached it: a rejected credential, on a step that repeats
// "unclassified" failures, lost the repeat its workflow asks for. The prompt is
// at 97%: 97,000 of the 110,000 window less 10,000 kept for the answer.
//
// Found at: review, observed at executor-e2e.
func TestRefusedAnswer1677_AFullPromptKeepsTheConfiguredRepeat(t *testing.T) {
	answered := `{"status":"COMPLETED","message":"done","approved":["ALPHA"],` + usageFull1629 + `}`
	step := registry.WorkflowStep{Retry: registry.WorkflowStepRetry{MaxAttempts: 2, InitialDelay: "1ms", On: []string{"unclassified"}}}
	task, prompts := runRefusedAudited1629(t, rejectedOnce1677{}, step, []string{"approved"}, "", answered)
	require.Equal(t, persistence.TaskStatusCompleted, task.Status)
	require.Len(t, prompts, 2)
}
