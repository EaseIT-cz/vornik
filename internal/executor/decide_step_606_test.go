package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #606 (collaborative-steps design §2.2): the decide step's
// conversion, its environment allowlist and the verifier path.

func TestDecideEnv_KeepsOnlyTheAllowlist_606(t *testing.T) {
	in := map[string]string{
		"VORNIK_STEP_MODE": "decide", "WORKSPACE": "/app/workspace", "GOMODCACHE": "/deps/go", "GOFLAGS": "-mod=mod",
		"VORNIK_API_KEY": "sk", "VORNIK_LLM_API_KEY": "sk", "VORNIK_API_URL": "unix:///s", "VORNIK_LLM_MODEL": "m",
		"BROKER_API_KEY": "secret", "MY_PROJECT_THING": "x", "GOPRIVATE_TOKEN": "t",
		// Security review 2026-12-10: a GO prefix would have passed this one.
		"GOOGLE_APPLICATION_CREDENTIALS": "/secrets/sa.json",
		"GOPROXY":                        "https://user:pass@proxy.example/",
	}
	out := decideEnv(in)
	assert.Equal(t, map[string]string{"VORNIK_STEP_MODE": "decide", "WORKSPACE": "/app/workspace", "GOMODCACHE": "/deps/go", "GOFLAGS": "-mod=mod"}, out)
}

func TestDecideAsAgentStep_VerifierWrapsCandidatesAsUntrusted_606(t *testing.T) {
	e, _, _, _, tr := setup()
	parent := &persistence.Task{ID: "par", ProjectID: "p1", Attempt: 1}
	tr.AddTask(parent)
	pid, mode := "par", persistence.DelegationModeParallel
	for i, br := range []string{"attempt-1", "attempt-2"} {
		payload, _ := json.Marshal(map[string]any{"parallel_step_id": "attempt", "parent_attempt": 1, "branch_id": br,
			"context": map[string]any{"no_merge_back": true}})
		tr.AddTask(&persistence.Task{ID: "c" + string(rune('1'+i)), ParentTaskID: &pid, DelegationMode: &mode,
			Status: persistence.TaskStatusCompleted, Payload: payload})
	}
	state := &executionState{ParallelBase: &ParallelBaseState{StepID: "attempt", Attempt: 1, BaseCommit: "abc123",
		BranchIDs: []string{"attempt-1", "attempt-2"}, Models: []string{"m-a", "m-b"}, Role: "implementer"}}
	step := registry.WorkflowStep{Type: "decide", OnSuccess: "done", Decide: &registry.WorkflowDecide{Candidate: "c.patch", VerifierRole: "reviewer"}}
	run, spec, err := e.decideAsAgentStep(context.Background(), parent, "decide", step, state)
	require.NoError(t, err)
	assert.Nil(t, spec, "the verifier path runs no decider")
	assert.Equal(t, "agent", run.Type)
	assert.Equal(t, "reviewer", run.Role)
	assert.False(t, run.StageChildArtifacts, "candidates go into the prompt, wrapped, not as raw files")
	assert.True(t, strings.Contains(run.Prompt, "winner"), "the fixed rubric asks for one winner")

	// With tests: the branches' role, staged candidates, a spec per branch.
	step.Decide = &registry.WorkflowDecide{Candidate: "c.patch", Command: "go test ./..."}
	run, spec, err = e.decideAsAgentStep(context.Background(), parent, "decide", step, state)
	require.NoError(t, err)
	assert.Equal(t, "implementer", run.Role)
	assert.True(t, run.StageChildArtifacts)
	cands := spec["candidates"].([]map[string]any)
	require.Len(t, cands, 2)
	// These attempts stored no candidate, so the decider is told so (an empty
	// path, "no candidate"), never a path to a file nobody staged.
	assert.Equal(t, "", cands[0]["path"])
	assert.Equal(t, "m-b", cands[1]["model"])
	_, hasMode := spec["mode"]
	assert.False(t, hasMode, "command mode sends no mode: the helper's default")
	assert.Contains(t, spec["protected"], "**/pytest.ini", "command mode protects the guard files (design §2.6 item 7)")

	// cross_test (design §2.6): the mode and the test globs reach the helper,
	// and max_total covers N + N² runs.
	step.Decide = &registry.WorkflowDecide{Candidate: "c.patch", Command: "go test ./...", Timeout: "2m", Mode: registry.DecideModeCrossTest}
	run, spec, err = e.decideAsAgentStep(context.Background(), parent, "decide", step, state)
	require.NoError(t, err)
	assert.Equal(t, registry.DecideModeCrossTest, spec["mode"])
	assert.Equal(t, registry.DefaultDecideTests, spec["tests"])
	assert.Equal(t, 12*60, spec["max_total_s"], "2 candidates: 2 + 4 runs × 2m")
	assert.Contains(t, run.Prompt, "cross-testing")

	// Review f9f3 F3: no base commit, no comparison.
	noBase := *state.ParallelBase
	noBase.BaseCommit = ""
	_, _, err = e.decideAsAgentStep(context.Background(), parent, "decide", step, &executionState{ParallelBase: &noBase})
	require.ErrorContains(t, err, "no base commit")

	// No fan-out record: refused, naming why.
	_, _, err = e.decideAsAgentStep(context.Background(), parent, "decide", step, &executionState{})
	require.ErrorContains(t, err, "join of a parallel step")
}

// The arm D pilot (2026-12-12): the store keeps candidate.patch as
// candidate-<date>-<4 hex>.patch. The decider must find it under that name,
// and the wider glob must not let a sibling such as candidate-notes.patch
// pass for the candidate; the verifier reads the same file.
func TestChildCandidate_FindsTheHarvestedNameOnly_606(t *testing.T) {
	dir := t.TempDir()
	cand := filepath.Join(dir, "cand.patch")
	notes := filepath.Join(dir, "notes.patch")
	require.NoError(t, os.WriteFile(cand, []byte("the candidate"), 0o600))
	require.NoError(t, os.WriteFile(notes, []byte("notes"), 0o600))
	child := &persistence.Task{ID: "task_childcand0001", DelegationMode: delegationMode(persistence.DelegationModeParallel)}
	er := &gatherFakeExecRepo{execs: []*persistence.Execution{completedExec("exec_cc1", child.ID, t0)}}
	ar := &gatherFakeArtifactRepo{artifacts: []*persistence.Artifact{
		artifactFor("exec_cc1", child.ID, "candidate-notes-20261212-0cc1.patch", notes),
		artifactFor("exec_cc1", child.ID, "candidate-20261212-0cc1.patch", cand),
	}}
	e := newGatherExecutor(er, ar)

	assert.Equal(t, "candidate*.patch", candidateGlob("candidate.patch"))
	staged, src := e.childCandidate(context.Background(), child, "candidate.patch")
	assert.Equal(t, childShortID(child.ID)+"-candidate-20261212-0cc1.patch", staged)
	assert.Equal(t, cand, src)
	assert.Equal(t, "the candidate", e.childOutputText(context.Background(), child, "candidate.patch"))

	staged, src = e.childCandidate(context.Background(), child, "other.patch")
	assert.Empty(t, staged, "a child without the declared candidate has none")
	assert.Empty(t, src)
	assert.Empty(t, e.childOutputText(context.Background(), child, "other.patch"))
}

// The arm D pilot 5 (2026-12-12): the decider's result was checked against
// the coder role's required keys and failed as a schema violation.
func TestOutputContract_ADecideStepHasNone_606(t *testing.T) {
	schema := &registry.OutputSchema{}
	keys := []string{"implementation:object"}
	k, s := outputContract(keys, &agentInputOpts{Decide: map[string]any{"mode": "cross_test"}, EffectiveSchema: schema})
	assert.Nil(t, k)
	assert.Nil(t, s)
	k, s = outputContract(keys, &agentInputOpts{EffectiveSchema: schema})
	assert.Equal(t, keys, k, "an ordinary step keeps its role's contract")
	assert.Same(t, schema, s)
	k, s = outputContract(keys, nil)
	assert.Equal(t, keys, k)
	assert.Nil(t, s)
}
