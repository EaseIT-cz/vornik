package executor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1312: the payload of a call was stored under args, which no agent
// reads. The called agent's whole task was "see args.cross_project_payload".
func TestCallProject_TheCalledAgentReadsTheInput_1312(t *testing.T) {
	for name, tc := range map[string]struct {
		payload map[string]any
		want    []string
		not     []string
	}{
		"its own prompt and fields": {map[string]any{"prompt": "Review the diff.", "issue": 1303, "note": "a < b & c"},
			[]string{"Review the diff.\n\nInput from the calling workflow (JSON):", `"issue": 1303`, `"note": "a < b & c"`}, []string{"asks for this work", `"prompt"`}},
		"only a prompt":        {map[string]any{"prompt": "Review the diff."}, []string{"Review the diff."}, []string{"JSON"}},
		"fields without one":   {map[string]any{"url": "https://a.example"}, []string{"A workflow of project caller asks for this work.", `"url": "https://a.example"`}, nil},
		"a prompt not in text": {map[string]any{"prompt": 7}, []string{"A workflow of project caller", `"prompt": 7`}, nil},
		"nothing":              {nil, []string{"A workflow of project caller asks for this work."}, []string{"JSON"}},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(tc.payload)
			require.NoError(t, err)
			called := &persistence.Task{Payload: buildCalleePayload("caller", tc.payload, raw, nil, 1)}
			_, prompt, _, _ := extractAgentPayloadContext(called) // what the first agent step reads
			for _, w := range tc.want {
				assert.Contains(t, prompt, w)
			}
			for _, w := range tc.not {
				assert.NotContains(t, prompt, w)
			}
			assert.Equal(t, 1, readCarriedCallDepth(called))
		})
	}
}

// The first task of a spawned project had the same gap.
func TestSpawnProject_TheFirstTaskReadsTheInput_1312(t *testing.T) {
	e, tasks := newCallProjectExecutor(&MockWorkflowResolver{}, newMockCPCRepo())
	id, err := e.seedInitialTask(context.Background(), &persistence.Task{ID: "t", ProjectID: "caller"}, "spawned",
		&registry.WorkflowInitialTask{Payload: map[string]any{"prompt": "Set the desk up.", "tier": "standard"}})
	require.NoError(t, err)
	first, err := tasks.Get(context.Background(), id)
	require.NoError(t, err)
	_, prompt, _, _ := extractAgentPayloadContext(first)
	assert.Contains(t, prompt, "Set the desk up.")
	assert.Contains(t, prompt, `"tier": "standard"`)
}

// An agent's normal result has no schema field. Without expect.schema it is an
// answer; with it the rule is the old one.
func TestResolveCPC_AnOrdinaryResultIsAnAnswer_1312(t *testing.T) {
	for name, tc := range map[string]struct {
		schema, result string
		want           persistence.CrossProjectCallStatus
	}{
		"no schema asked":     {"", `{"status":"COMPLETED","message":"NOT GREEN: one finding"}`, persistence.CPCStatusCompleted},
		"no schema, no JSON":  {"", `not json`, persistence.CPCStatusRejected},
		"a schema was asked":  {"x.v1", `{"status":"COMPLETED","message":"m"}`, persistence.CPCStatusRejected},
		"and the result says": {"x.v1", `{"schema":"x.v1","status":"ok"}`, persistence.CPCStatusCompleted},
	} {
		t.Run(name, func(t *testing.T) {
			cpc := newMockCPCRepo()
			cpc.rows["c1"] = &persistence.CrossProjectCall{ID: "c1", CallerTaskID: "t", ExpectedSchema: tc.schema, Status: persistence.CPCStatusRunning}
			e, _ := newCallProjectExecutor(&MockWorkflowResolver{}, cpc)
			id := "c1"
			e.resolveCrossProjectCallForTask(context.Background(), &persistence.Task{ID: "t2", CrossProjectCallID: &id, ResultEnvelope: []byte(tc.result)}, true)
			assert.Equal(t, tc.want, cpc.rows["c1"].Status)
			if name == "no schema asked" {
				assert.Contains(t, string(envelopeData(cpc.rows["c1"].ResultEnvelope)), "NOT GREEN: one finding", "${outputs.<step>.message} reads it")
			}
		})
	}
}

// A result also carries the log of the agent's tool calls: files and memory of
// the called project. The caller gets the answer without it.
func TestResolveCPC_TheToolLogStaysInTheCalledProject_1312(t *testing.T) {
	cpc := newMockCPCRepo()
	cpc.rows["c1"] = &persistence.CrossProjectCall{ID: "c1", CallerTaskID: "t", Status: persistence.CPCStatusRunning}
	e, _ := newCallProjectExecutor(&MockWorkflowResolver{}, cpc)
	id := "c1"
	e.resolveCrossProjectCallForTask(context.Background(), &persistence.Task{ID: "t2", CrossProjectCallID: &id,
		ResultEnvelope: []byte(`{"status":"COMPLETED","message":"GREEN","review":{"approved":true},"usage":{"iterations":3},"toolAudit":[{"tool":"memory_search","output":"a private note"}]}`)}, true)
	assert.JSONEq(t, `{"status":"COMPLETED","message":"GREEN","review":{"approved":true}}`, string(cpc.rows["c1"].ResultEnvelope))
}

// inputStore keeps what a call copies.
type inputStore struct {
	recordingArtifactStore
	project string
	files   map[string]string
}

func (s *inputStore) StoreInput(_ context.Context, project, name, path string) (*persistence.Artifact, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s.project, s.files[name] = project, string(b)
	return &persistence.Artifact{ID: "art-" + name, ProjectID: project, Name: name, StoragePath: "/store/" + project + "/" + name}, nil
}

// A call hands over the newest file of each name that earlier steps wrote; it
// creates nothing when one is missing or they are too large.
func TestCallProject_Files_1312(t *testing.T) {
	withInterProjectEnabled(t)
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte(text), 0o600))
		return p
	}
	old, newest := write("old", "old diff"), write("new", "new diff")
	full, over := write("full", strings.Repeat("x", callFilesMaxBytes-8)), write("over", strings.Repeat("x", callFilesMaxBytes-7))
	state := executionState{StepHandoffs: map[string][]map[string]string{
		"fix":    {{"name": "change.diff", "sourcePath": old}},
		"review": {{"name": "change.diff", "sourcePath": newest}, {"name": "full.txt", "sourcePath": full}, {"name": "over.txt", "sourcePath": over}, {"name": "gone.txt", "sourcePath": filepath.Join(dir, "gone")}},
	}}
	for name, tc := range map[string]struct {
		files []string
		want  string // "" = the call is made
	}{
		"the newest":       {[]string{"change.diff"}, ""},
		"exactly 5 MB":     {[]string{"change.diff", "full.txt"}, ""},
		"one byte over":    {[]string{"change.diff", "over.txt"}, "the limit is 5242880"},
		"no step wrote it": {[]string{"change.diff", "notes.md"}, "no earlier step wrote artifacts/out/notes.md"},
		"not readable":     {[]string{"gone.txt"}, "cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			cpc, store := newMockCPCRepo(), &inputStore{files: map[string]string{}}
			e, tasks := newCallProjectExecutor(&MockWorkflowResolver{projects: map[string]*registry.Project{
				"caller": {ID: "caller"}, "architect": {ID: "architect", AcceptCallsFrom: []string{"caller"}}}}, cpc)
			e.artifactStore, e.logger = store, zerolog.Nop()
			step := makeCallStep()
			step.Files = tc.files
			res, err := e.handleCallProjectStep(context.Background(), &persistence.Task{ID: "t", ProjectID: "caller"}, &persistence.Execution{ID: "x"},
				"call", step, nil, autoResumeHandoff(state, []string{"fix", "review"}))
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				assert.Empty(t, cpc.rows)
				assert.Empty(t, store.files, "nothing is copied before all files are checked")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "architect", store.project)
			assert.Equal(t, "new diff", store.files["change.diff"])
			called, err := tasks.Get(context.Background(), res.CalleeTaskID)
			require.NoError(t, err)
			_, _, inputs, _ := extractAgentPayloadContext(called)
			assert.Contains(t, inputs, "/store/architect/change.diff")
			assert.Contains(t, string(called.Payload), `"inputArtifactIDs":["art-change.diff"`)
		})
	}
}
