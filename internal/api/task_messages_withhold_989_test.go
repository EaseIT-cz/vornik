package api

// GitHub #989 (GDPR design §4.27.2 item 1). Found at review (the design
// sweep), observable at integration (this HTTP handler): an agent's per-task
// key read task messages linked to a restricted subject. Through the
// production middleware into real SQLite, as #832's test is.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

func TestAgentTaskKey989_ARestrictedMessageIsWithheldFromTheAgent(t *testing.T) {
	rig, h, key := agentKeyChain463(t, persistence.TaskStatusRunning)
	ctx := context.Background()
	restricted := &persistence.TaskMessage{ID: "tm-989-secret", TaskID: tcTaskID,
		AuthorKind: persistence.TaskMessageAuthorOperator, MessageKind: persistence.TaskMessageKindMessage,
		Content: "SECRET note about the subject", CreatedAt: time.Now().UTC()}
	require.NoError(t, rig.repo.Insert(ctx, restricted))
	require.NoError(t, rig.repo.Insert(ctx, &persistence.TaskMessage{TaskID: tcTaskID,
		AuthorKind: persistence.TaskMessageAuthorOperator, MessageKind: persistence.TaskMessageKindMessage,
		Content: "ordinary note", CreatedAt: time.Now().UTC()}))
	lift := sqlitetest.RestrictRow(t, rig.db, "task_messages", restricted.ID, tcProjectID)

	rec := getAs832(h, key, tcTaskID)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "SECRET note")
	require.Contains(t, rec.Body.String(), "ordinary note")
	require.Contains(t, rec.Body.String(), persistence.WithheldLine(1, "message(s)"))

	lift()
	rec = getAs832(h, key, tcTaskID)
	require.Contains(t, rec.Body.String(), "SECRET note", "after the lift the agent reads it again")
	require.NotContains(t, rec.Body.String(), "withheld")
}

// An operator's project key still reads a restricted message (the console
// marks it; GDPR design §4.27.2 item 3).
func TestProjectKey989_StillReadsARestrictedMessage(t *testing.T) {
	rig := newAuthorRig432(t, persistence.TaskStatusRunning, true)
	ctx := context.Background()
	m := &persistence.TaskMessage{ID: "tm-989-op", TaskID: tcTaskID,
		AuthorKind: persistence.TaskMessageAuthorOperator, MessageKind: persistence.TaskMessageKindMessage,
		Content: "SECRET note the operator may read", CreatedAt: time.Now().UTC()}
	require.NoError(t, rig.repo.Insert(ctx, m))
	sqlitetest.RestrictRow(t, rig.db, "task_messages", m.ID, tcProjectID)
	rec := getAs832(rig.chain, rig.bearer, tcTaskID)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "SECRET note the operator may read")
}

// The operator's read names the restricted messages (GDPR design §4.27.2
// item 3), so a client can mark them.
func TestProjectKey989_TheReadNamesTheRestrictedMessages(t *testing.T) {
	rig := newAuthorRig432(t, persistence.TaskStatusRunning, true)
	rig.srv.SetRestrictionMarks(persistence.NewSQLRestrictionScreen(rig.db))
	ctx := context.Background()
	m := &persistence.TaskMessage{ID: "tm-989-mark", TaskID: tcTaskID,
		AuthorKind: persistence.TaskMessageAuthorOperator, MessageKind: persistence.TaskMessageKindMessage,
		Content: "a note", CreatedAt: time.Now().UTC()}
	require.NoError(t, rig.repo.Insert(ctx, m))
	rec := getAs832(rig.chain, rig.bearer, tcTaskID)
	require.NotContains(t, rec.Body.String(), "restrictedIds")
	sqlitetest.RestrictRow(t, rig.db, "task_messages", m.ID, tcProjectID)
	rec = getAs832(rig.chain, rig.bearer, tcTaskID)
	require.Contains(t, rec.Body.String(), `"restrictedIds":["tm-989-mark"]`)
}
