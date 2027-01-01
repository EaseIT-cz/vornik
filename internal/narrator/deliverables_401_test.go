package narrator

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

// GitHub #401: the completion push attaches only the files the workflow names.
func TestCompletionPush401_SendsOnlyTheNamedFiles(t *testing.T) {
	for named, want := range map[string]string{"report.md": "report-20261225-ab12.md", "other.md": ""} {
		task := &persistence.Task{ID: "t1", ProjectID: "p1", ChatTurnID: strp("chat_1")}
		ch := &fakeChannelCP{name: "telegram"}
		n, _ := newChatPushNarrator(t, task, &persistence.ChatAuditEntry{ID: "chat_1", ChatID: "555", ProjectID: "p1"}, ch, true)
		n.Artifacts = fakeArtifactListerCP{byExec: map[string][]*persistence.Artifact{"exec1": {
			{ID: "a1", Name: "report-20261225-ab12.md", ArtifactClass: persistence.ArtifactClassOutput},
			{ID: "a2", Name: "ledger-20261225-ab12.json", ArtifactClass: persistence.ArtifactClassOutput},
		}}}
		snapshot, err := json.Marshal(&registry.Workflow{ID: "wf", Deliverables: []string{named}})
		require.NoError(t, err)
		n.Runs = &mocks.MockExecutionRepository{GetByTaskIDFunc: func(context.Context, string) (*persistence.Execution, error) {
			return &persistence.Execution{WorkflowSnapshot: snapshot}, nil
		}}
		st := newExecutionState("exec1", "p1", "t1", time.Now())
		n.states["exec1"] = st
		n.emitLine(context.Background(), "exec1", st, triggerCompletion, templateInput{Success: true}, "", "", persistence.ExecutionNarrationKindCompletion)

		require.Len(t, ch.sent, 1)
		require.NotContains(t, ch.sent[0].Text, "ledger")
		if want == "" {
			require.Empty(t, ch.sent[0].Attachments)
			require.Contains(t, ch.sent[0].Text, "Task t1 made none of the files its workflow sends. 2 other files")
			continue
		}
		require.Len(t, ch.sent[0].Attachments, 1)
		require.Equal(t, want, ch.sent[0].Attachments[0].Name)
		require.Contains(t, ch.sent[0].Text, "1 other file was not sent")
	}
}
