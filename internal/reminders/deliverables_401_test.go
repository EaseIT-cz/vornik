package reminders

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

// GitHub #401: the weekly triage's reminder arrived with every working file.
func TestReminder401_SendsOnlyTheNamedFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		named []string
		want  []string
		note  string
	}{
		"named":    {[]string{"morning-briefing-*.md"}, []string{"morning-briefing-2026-08-22-20260822-68ea.md"}, "1 other file was not sent; it is on the page of task task_writer."},
		"no match": {[]string{"report.md"}, nil, "Task task_router made none of the files its workflow sends. 2 other files were not sent; they are on the page of task task_writer."},
		"no names": {nil, []string{"ledger-20260822-68ea.json", "morning-briefing-2026-08-22-20260822-68ea.md"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			files, n, root := treeFixture(t)
			repo := n.artifactRepo.(*mocks.MockArtifactRepository)
			inner := repo.ListFunc
			repo.ListFunc = func(ctx context.Context, f persistence.ArtifactFilter) ([]*persistence.Artifact, error) {
				rows, err := inner(ctx, f)
				if *f.TaskID == "task_writer" {
					rows = append(rows, &persistence.Artifact{ID: "a_brief2", Name: "ledger-20260822-68ea.json", ArtifactClass: persistence.ArtifactClassOutput, CreatedAt: rows[0].CreatedAt})
				}
				return rows, err
			}
			n.artifactReader.(stubReminderArtifactReader)["a_brief2"] = []byte("{}")
			snapshot, err := json.Marshal(&registry.Workflow{ID: "wf", Deliverables: tc.named})
			require.NoError(t, err)
			WithRunReaders(
				&mocks.MockTaskRepository{GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
					task := &persistence.Task{ID: id}
					if id == "task_writer" {
						task.ParentTaskID = &root.ID
					}
					return task, nil
				}},
				&mocks.MockExecutionRepository{GetByTaskIDFunc: func(_ context.Context, id string) (*persistence.Execution, error) {
					if id != root.ID {
						return nil, persistence.ErrNotFound
					}
					return &persistence.Execution{WorkflowSnapshot: snapshot}, nil
				}},
			)(n)

			n.NotifyTaskCompleted(context.Background(), root, true, "done")

			require.Equal(t, tc.want, files.names)
			sent := n.resolver.(*stubResolver).channels["slack"].(*stubChannel).sent
			require.Len(t, sent, 1)
			if tc.note == "" {
				require.NotContains(t, sent[0], "not sent")
			} else {
				require.Contains(t, sent[0], tc.note)
			}
			require.NotContains(t, sent[0], "ledger", "a working file is not named")
		})
	}
}
