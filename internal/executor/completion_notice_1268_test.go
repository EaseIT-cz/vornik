package executor

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/textutil"
)

// GitHub #1268: only a recovery end speaks in the completion notice, and a
// secret in the workflow file does not leave with it.
func TestRecoveryEndText_1268(t *testing.T) {
	ctx := context.Background()
	token := "ghp_" + strings.Repeat("W2eR5tY8uI", 4)[:36]
	snapshot, err := json.Marshal(&registry.Workflow{ID: "wf", Terminals: map[string]registry.WorkflowTerminal{
		"done":    {Status: "COMPLETED", Message: "Deep research complete"},
		"partial": {Status: "COMPLETED", Recovery: true, Message: "A part is missing, see " + token},
		"silent":  {Status: "COMPLETED", Recovery: true},
	}})
	require.NoError(t, err)
	detector, err := secrets.NewMultiDetector(secrets.Config{})
	require.NoError(t, err)
	repo := NewMockExecRepo()
	e := NewWithOptions(NewMockRuntime(), repo, NewMockArtifactRepo(), NewMockTaskRepo(), nil, WithSecrets(detector, nil))
	text := func(end string) string {
		x := &persistence.Execution{ID: "e-" + end, TaskID: "t-" + end, CurrentStepID: &end}
		require.NoError(t, repo.Create(ctx, x))
		require.NoError(t, repo.SetWorkflowSnapshot(ctx, x.ID, snapshot))
		return e.recoveryEndText(ctx, x)
	}
	require.Empty(t, text("done"))
	require.Empty(t, text("silent"))
	got := text("partial")
	require.Contains(t, got, "A part is missing, see ")
	require.NotContains(t, got, token)

	require.Equal(t, "Task completed successfully", CompletionNotice("", nil))
	require.Equal(t, "Missing.", CompletionNotice("Missing.", nil), "no \"successfully\" beside what is missing")
}

// GitHub #1268, review of 0db19a676: an answer that ends in a JSON example is
// an answer. The first version read "prose, blank line, JSON object" as an end
// message before a structured result, and kept only one field of the example.
func TestCompletionNotice_1268_ProseBeforeJSONIsKeptWhole(t *testing.T) {
	const answer = "The final config is:\n\n" + `{"name":"svc","port":8080,"message":"hi"}`
	require.Equal(t, answer, textutil.HumanizeTaskMessage(answer))
	notice := CompletionNotice("One part is missing.", []byte(`{"message":"The final config is:\n\n{\"name\":\"svc\",\"port\":8080,\"message\":\"hi\"}"}`))
	require.Equal(t, "One part is missing.\n\n"+answer, textutil.HumanizeTaskMessage(notice))
}

// The notice humanises the result before the end message is joined to it, so
// an end message of any shape stays whole and the JSON never reaches a chat.
func TestCompletionNotice_1268_EndMessageBeforeAStructuredResult(t *testing.T) {
	result := []byte(`{"message":"{\"approved\":true,\"feedback\":\"Good.\"}"}`)
	human := textutil.HumanizeTaskMessage(`{"approved":true,"feedback":"Good."}`)
	require.NotContains(t, human, "{")
	for _, end := range []string{"One part is missing.", "One part is missing.\n\nRun it again to get it."} {
		require.Equal(t, end+"\n\n"+human, textutil.HumanizeTaskMessage(CompletionNotice(end, result)))
	}
}
