package api

// GitHub #1114 part 2 (push design, amendment 2026-12-15, change 1): the
// REST answer moved onto taskanswer. The one behaviour change on this path
// is the 64 KiB cut; the response, status code and texts are unchanged.

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

func TestAnswerCheckpoint1114_AnAnswerIsCutAt64KiBAndStillResumes(t *testing.T) {
	rig := newAuthorRig432(t, persistence.TaskStatusAwaitingInput, true)
	cp := &persistence.TaskMessage{TaskID: tcTaskID, AuthorKind: persistence.TaskMessageAuthorLead,
		MessageKind: persistence.TaskMessageKindCheckpoint, Content: "which?", CreatedAt: time.Now().UTC()}
	require.NoError(t, rig.repo.Insert(context.Background(), cp))
	rec := rig.post(t, "/messages/"+cp.ID+"/answer", `{"content":"`+strings.Repeat("ab ", 22000)+`"}`) // 66,000 bytes: under the 64 KiB + 4 KiB body cap, over the 64 KiB cut
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"requeued":true`)
	var n int
	require.NoError(t, rig.db.QueryRow(`SELECT length(content) FROM task_messages WHERE message_kind = ?`,
		persistence.TaskMessageKindAnswer).Scan(&n))
	require.LessOrEqual(t, n, 64*1024)
	require.Greater(t, n, 0)
}
