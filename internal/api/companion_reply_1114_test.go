package api

// GitHub #1114 part 2 (push design, amendment 2026-12-15, change 2): a
// client answers its own waiting task with reply. Ownership is checked
// before anything about the task is read out; approvals, budget and taint
// questions are refused; every refusal writes nothing.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

type replyRig1114 struct {
	srv   *Server
	keys  *memAPIKeyRepo
	tasks *sqlite.TaskRepository
	msgs  *sqlite.TaskMessageRepository
	raw   string
	key   *persistence.APIKey
}

func newReplyRig1114(t *testing.T) replyRig1114 {
	t.Helper()
	db := sqlitetest.Memory(t)
	r := replyRig1114{keys: &memAPIKeyRepo{}, tasks: sqlite.NewTaskRepository(db.DB), msgs: sqlite.NewTaskMessageRepository(db.DB)}
	r.srv = &Server{logger: zerolog.Nop(), apiKeyRepo: r.keys, taskRepo: r.tasks, taskMessageRepo: r.msgs, projectRegistry: seedRegistry(t)}
	r.raw, r.key = seedCompanionKey(t, r.keys, "alpha", nil)
	return r
}

// task creates a task owned by owner ("" for none) in status; with ask it
// opens a checkpoint (metadata meta) and returns its id.
func (r replyRig1114) task(t *testing.T, id, owner string, status persistence.TaskStatus, ask bool, meta string) string {
	t.Helper()
	now := time.Now().UTC()
	wf := "w"
	tk := &persistence.Task{ID: id, ProjectID: "alpha", WorkflowID: &wf, Status: status, Payload: []byte(`{}`),
		MaxAttempts: 3, CreatedAt: now, UpdatedAt: now, CreationSource: persistence.TaskCreationSourceCompanion}
	if owner != "" {
		tk.CreatedByAPIKeyID = &owner
	}
	require.NoError(t, r.tasks.Create(context.Background(), tk))
	if !ask {
		return ""
	}
	cp := &persistence.TaskMessage{TaskID: id, AuthorKind: persistence.TaskMessageAuthorLead,
		MessageKind: persistence.TaskMessageKindCheckpoint, Content: "Which day suits you?", CreatedAt: now}
	if meta != "" {
		cp.Metadata = []byte(meta)
	}
	require.NoError(t, r.msgs.Insert(context.Background(), cp))
	return cp.ID
}

func (r replyRig1114) rows(t *testing.T, id string) int {
	all, err := r.msgs.List(context.Background(), persistence.TaskMessageFilter{TaskID: id})
	require.NoError(t, err)
	return len(all)
}

func (r replyRig1114) status(t *testing.T, id string) persistence.TaskStatus {
	got, err := r.tasks.Get(context.Background(), id)
	require.NoError(t, err)
	return got.Status
}

func TestReply1114_AnswersTheKeysOwnQuestionAndResumesIt(t *testing.T) {
	r := newReplyRig1114(t)
	cp := r.task(t, "t-ask", r.key.ID, persistence.TaskStatusAwaitingInput, true, "")
	text, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "t-ask", "text": "Tuesday", "checkpoint_id": cp})
	require.False(t, isErr, text)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Equal(t, true, out["answered"])
	assert.Equal(t, cp, out["checkpoint_id"])
	assert.Equal(t, "QUEUED", out["status"])
	assert.Equal(t, persistence.TaskStatusQueued, r.status(t, "t-ask"))
	all, _ := r.msgs.List(context.Background(), persistence.TaskMessageFilter{TaskID: "t-ask"})
	last := all[len(all)-1]
	assert.Equal(t, persistence.TaskMessageKindAnswer, last.MessageKind)
	require.NotNil(t, last.ParentID)
	assert.Equal(t, cp, *last.ParentID)
	assert.Equal(t, "Tuesday", last.Content)
	assert.Contains(t, string(last.Metadata), `"via":"companion"`)
}

func TestReply1114_AnswersAParkWithoutAQuestion(t *testing.T) {
	r := newReplyRig1114(t)
	r.task(t, "t-park", r.key.ID, persistence.TaskStatusAwaitingInput, false, "")
	text, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "t-park", "text": "carry on"})
	require.False(t, isErr, text)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	assert.Nil(t, out["checkpoint_id"], "null for a park")
	assert.Equal(t, persistence.TaskStatusQueued, r.status(t, "t-park"))
}

// Another key's task, in every state the later checks test, answers
// exactly the not-found text: nothing about it is read out.
func TestReply1114_AnotherKeysTaskIsNotFoundInEveryState(t *testing.T) {
	r := newReplyRig1114(t)
	cases := []struct {
		id     string
		status persistence.TaskStatus
		ask    bool
		meta   string
	}{
		{"f-appr", persistence.TaskStatusAwaitingApproval, false, ""},
		{"f-done", persistence.TaskStatusCompleted, false, ""},
		{"f-q", persistence.TaskStatusAwaitingInput, true, ""},
		{"f-budget", persistence.TaskStatusAwaitingInput, true, `{"kind":"decision","decision":{"kind":"budget"}}`},
		{"f-park", persistence.TaskStatusAwaitingInput, false, ""},
	}
	for _, c := range cases {
		cp := r.task(t, c.id, "akey-someone-else", c.status, c.ask, c.meta)
		for _, args := range []map[string]any{{"task_id": c.id, "text": "x"}, {"task_id": c.id, "text": "x", "checkpoint_id": "cp-guess"}} {
			text, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", args)
			require.True(t, isErr, c.id)
			assert.Equal(t, "task "+c.id+" not found", strings.TrimSpace(text), c.id)
			assert.NotContains(t, text, string(c.status), c.id)
			if cp != "" {
				assert.NotContains(t, text, cp, c.id)
			}
		}
		before := r.rows(t, c.id)
		assert.Equal(t, before, r.rows(t, c.id))
	}
	r.task(t, "f-console", "", persistence.TaskStatusAwaitingInput, true, "")
	text, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "f-console", "text": "x"})
	require.True(t, isErr)
	assert.Equal(t, "task f-console not found", strings.TrimSpace(text), "a task with no creating key is never this key's")
	text, isErr = cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "no-such", "text": "x"})
	require.True(t, isErr)
	assert.Equal(t, "task no-such not found", strings.TrimSpace(text))
}

func TestReply1114_RefusalsWriteNothing(t *testing.T) {
	r := newReplyRig1114(t)
	cpQ := r.task(t, "t-q", r.key.ID, persistence.TaskStatusAwaitingInput, true, "")
	r.task(t, "t-park", r.key.ID, persistence.TaskStatusAwaitingInput, false, "")
	r.task(t, "t-appr", r.key.ID, persistence.TaskStatusAwaitingApproval, false, "")
	r.task(t, "t-done", r.key.ID, persistence.TaskStatusCompleted, false, "")
	r.task(t, "t-budget", r.key.ID, persistence.TaskStatusAwaitingInput, true, `{"kind":"decision","decision":{"kind":"budget"}}`)
	r.task(t, "t-taint", r.key.ID, persistence.TaskStatusAwaitingInput, true, `{"kind":"decision","decision":{"kind":"untrusted_review"}}`)
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"approval", map[string]any{"task_id": "t-appr", "text": "yes"}, "WAITING_FOR_APPROVAL"},
		{"completed", map[string]any{"task_id": "t-done", "text": "x"}, "NOT_WAITING: the task is COMPLETED"},
		{"stale question", map[string]any{"task_id": "t-q", "text": "x", "checkpoint_id": "cp-old"}, "QUESTION_CHANGED: the task's open question is " + cpQ},
		{"stale on a park", map[string]any{"task_id": "t-park", "text": "x", "checkpoint_id": "cp-old"}, "QUESTION_CHANGED: the task has no open question"},
		{"budget", map[string]any{"task_id": "t-budget", "text": "raise it"}, "OPERATOR_DECISION"},
		{"taint", map[string]any{"task_id": "t-taint", "text": "allow"}, "OPERATOR_DECISION"},
		{"empty", map[string]any{"task_id": "t-q", "text": "   "}, "text is required"},
		{"long", map[string]any{"task_id": "t-q", "text": strings.Repeat("x", 4001)}, "text is longer than 4000 characters"},
		{"no id", map[string]any{"text": "x"}, "task_id is required"},
	}
	for _, c := range cases {
		id, _ := c.args["task_id"].(string)
		before, statusBefore := 0, persistence.TaskStatus("")
		if id != "" {
			before, statusBefore = r.rows(t, id), r.status(t, id)
		}
		text, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", c.args)
		require.True(t, isErr, "%s: %s", c.name, text)
		assert.Contains(t, text, c.want, c.name)
		if id != "" {
			assert.Equal(t, before, r.rows(t, id), "%s wrote a row", c.name)
			assert.Equal(t, statusBefore, r.status(t, id), "%s changed the status", c.name)
		}
	}
}

func TestReply1114_ADelegateDisabledKeyIsRefused(t *testing.T) {
	r := newReplyRig1114(t)
	r.keys.rows[len(r.keys.rows)-1].DelegateDisabled = true // the stored row, which the request reads
	r.task(t, "t-q", r.key.ID, persistence.TaskStatusAwaitingInput, true, "")
	text, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "t-q", "text": "x"})
	require.True(t, isErr)
	assert.Contains(t, text, "DELEGATE_DISABLED")
	assert.Equal(t, 1, r.rows(t, "t-q"), "only the question")
}

func TestReply1114_ALostRaceAnswersNotWaitingWithTheFreshStatus(t *testing.T) {
	r := newReplyRig1114(t)
	r.task(t, "t-race", r.key.ID, persistence.TaskStatusAwaitingInput, false, "")
	r.srv.replyBeforeWrite1114 = func() { // the operator cancels between the checks and the write
		_, err := r.tasks.TransitionConditional(context.Background(), "t-race",
			[]persistence.TaskStatus{persistence.TaskStatusAwaitingInput}, persistence.TaskStatusCancelled, persistence.TransitionOpts{})
		require.NoError(t, err)
	}
	text, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "t-race", "text": "x"})
	require.True(t, isErr, text)
	assert.Contains(t, text, "NOT_WAITING: the task is CANCELLED")
	assert.Equal(t, 1, r.rows(t, "t-race"), "a lost race keeps its row, as the existing answer paths do")
}

func TestStatus1114_ShowsTheOpenQuestion(t *testing.T) {
	r := newReplyRig1114(t)
	cp := r.task(t, "t-q", r.key.ID, persistence.TaskStatusAwaitingInput, true, "")
	text, isErr := cmcpCallTool(t, r.srv, r.raw, "status", map[string]any{"task_id": "t-q"})
	require.False(t, isErr, text)
	var out struct {
		OpenQuestion *struct {
			CheckpointID string `json:"checkpoint_id"`
			Text         string `json:"text"`
		} `json:"open_question"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	require.NotNil(t, out.OpenQuestion, text)
	assert.Equal(t, cp, out.OpenQuestion.CheckpointID)
	assert.Equal(t, "Which day suits you?", out.OpenQuestion.Text)

	_, isErr = cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "t-q", "text": "Tuesday"})
	require.False(t, isErr)
	text, _ = cmcpCallTool(t, r.srv, r.raw, "status", map[string]any{"task_id": "t-q"})
	assert.NotContains(t, text, "open_question", "absent once answered")
}

// A broker task takes typed inputs only (broker design §5.2): reply refuses
// it, and status never shows its question, whose text is task content.
func TestReply1114_ABrokerTaskIsNeitherAnsweredNorShown(t *testing.T) {
	r := newReplyRig1114(t)
	r.srv.projectRegistry = seedBrokerRegistry(t)
	now := time.Now().UTC()
	wf := "mail-digest"
	owner := r.key.ID
	require.NoError(t, r.tasks.Create(context.Background(), &persistence.Task{ID: "t-broker", ProjectID: "alpha",
		WorkflowID: &wf, Status: persistence.TaskStatusAwaitingInput, Payload: []byte(`{}`), MaxAttempts: 3,
		CreatedAt: now, UpdatedAt: now, CreationSource: persistence.TaskCreationSourceCompanion, CreatedByAPIKeyID: &owner}))
	require.NoError(t, r.msgs.Insert(context.Background(), &persistence.TaskMessage{TaskID: "t-broker",
		AuthorKind: persistence.TaskMessageAuthorLead, MessageKind: persistence.TaskMessageKindCheckpoint,
		Content: "secret mail subject?", CreatedAt: now}))

	text, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "t-broker", "text": "x"})
	require.True(t, isErr)
	assert.Contains(t, text, "BROKER_TASK")
	assert.Equal(t, 1, r.rows(t, "t-broker"), "nothing written")
	text, _ = cmcpCallTool(t, r.srv, r.raw, "status", map[string]any{"task_id": "t-broker"})
	assert.NotContains(t, text, "open_question")
	assert.NotContains(t, text, "secret mail subject")
}
