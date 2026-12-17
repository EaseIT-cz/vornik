package taskanswer_test

// GitHub #1114 part 2 (push design, amendment 2026-12-15, change 1): one
// write path for an answer, shared by the REST answer, the console answer
// and the companion reply tool.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/taskanswer"
)

func strp(s string) *string { return &s }

type env struct {
	tasks *sqlite.TaskRepository
	msgs  *sqlite.TaskMessageRepository
}

func newEnv(t *testing.T) env {
	db := sqlitetest.Memory(t)
	return env{tasks: sqlite.NewTaskRepository(db.DB), msgs: sqlite.NewTaskMessageRepository(db.DB)}
}

// waiting creates a task in AWAITING_INPUT; with ask, it also opens a
// checkpoint and returns its id.
func (e env) waiting(t *testing.T, id string, ask bool) string {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := e.tasks.Create(ctx, &persistence.Task{ID: id, ProjectID: "p", WorkflowID: strp("w"),
		Status: persistence.TaskStatusAwaitingInput, Payload: []byte(`{}`), MaxAttempts: 3,
		CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if !ask {
		return ""
	}
	cp := &persistence.TaskMessage{TaskID: id, AuthorKind: persistence.TaskMessageAuthorLead,
		MessageKind: persistence.TaskMessageKindCheckpoint, Content: "Which day?", CreatedAt: now}
	if err := e.msgs.Insert(ctx, cp); err != nil {
		t.Fatal(err)
	}
	return cp.ID
}

func (e env) task(t *testing.T) *persistence.Task {
	t.Helper()
	got, err := e.tasks.Get(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (e env) last(t *testing.T, id string) *persistence.TaskMessage {
	t.Helper()
	all, err := e.msgs.List(context.Background(), persistence.TaskMessageFilter{TaskID: id})
	if err != nil || len(all) == 0 {
		t.Fatalf("messages: %v (%d)", err, len(all))
	}
	return all[len(all)-1]
}

func TestRecord1114_AnswersTheOpenQuestion(t *testing.T) {
	e := newEnv(t)
	cp := e.waiting(t, "t1", true)
	if got := e.task(t); got.OpenCheckpointID == nil || *got.OpenCheckpointID != cp {
		t.Fatalf("fixture: open checkpoint %v, want %s", got.OpenCheckpointID, cp)
	}
	id, err := taskanswer.Record(context.Background(), e.msgs, taskanswer.Input{
		TaskID: "t1", CheckpointID: cp, Content: "Tuesday", Metadata: []byte(`{"via":"companion"}`), Principal: "apikey:k1"})
	if err != nil || id == "" {
		t.Fatalf("Record: %q, %v", id, err)
	}
	m := e.last(t, "t1")
	if m.MessageKind != persistence.TaskMessageKindAnswer || m.ParentID == nil || *m.ParentID != cp ||
		m.Content != "Tuesday" || m.AuthorID == nil || *m.AuthorID != "apikey:k1" ||
		m.AuthorKind != persistence.TaskMessageAuthorOperator || string(m.Metadata) != `{"via":"companion"}` {
		t.Fatalf("answer row: %+v", m)
	}
	if got := e.task(t); got.OpenCheckpointID != nil {
		t.Fatalf("the checkpoint stays open: %v", *got.OpenCheckpointID)
	}
	ok, err := taskanswer.Resume(context.Background(), e.tasks, "t1")
	if err != nil || !ok || e.task(t).Status != persistence.TaskStatusQueued {
		t.Fatalf("Resume: %v %v, status %s", ok, err, e.task(t).Status)
	}
}

func TestRecord1114_AParkWithoutAQuestionGetsAMessage(t *testing.T) {
	e := newEnv(t)
	e.waiting(t, "t2", false)
	if _, err := taskanswer.Record(context.Background(), e.msgs, taskanswer.Input{TaskID: "t2", Content: "go on"}); err != nil {
		t.Fatal(err)
	}
	if m := e.last(t, "t2"); m.MessageKind != persistence.TaskMessageKindMessage || m.ParentID != nil {
		t.Fatalf("row: %+v", m)
	}
}

func TestRecord1114_CutsAt64KiB(t *testing.T) {
	e := newEnv(t)
	cp := e.waiting(t, "t3", true)
	if _, err := taskanswer.Record(context.Background(), e.msgs, taskanswer.Input{TaskID: "t3", CheckpointID: cp,
		Content: strings.Repeat("a ", 40*1024)}); err != nil {
		t.Fatal(err)
	}
	if n := len(e.last(t, "t3").Content); n > 64*1024 || n == 0 {
		t.Fatalf("content length %d, want 1..65536", n)
	}
}

func TestResume1114_ATaskNoLongerWaitingIsALostRaceNotAnError(t *testing.T) {
	e := newEnv(t)
	e.waiting(t, "t4", false)
	if ok, err := e.tasks.TransitionConditional(context.Background(), "t4",
		[]persistence.TaskStatus{persistence.TaskStatusAwaitingInput}, persistence.TaskStatusCancelled,
		persistence.TransitionOpts{}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	ok, err := taskanswer.Resume(context.Background(), e.tasks, "t4")
	if ok || err != nil {
		t.Fatalf("Resume on a cancelled task: %v, %v; want false, nil", ok, err)
	}
}

type failingResolve struct {
	persistence.TaskMessageRepository
}

func (failingResolve) MarkCheckpointResolved(context.Context, string, string) error {
	return errors.New("disk full")
}

func TestRecord1114_AFailedResolveIsErrResolveWithTheRowWritten(t *testing.T) {
	e := newEnv(t)
	cp := e.waiting(t, "t5", true)
	_, err := taskanswer.Record(context.Background(), failingResolve{e.msgs}, taskanswer.Input{TaskID: "t5", CheckpointID: cp, Content: "x"})
	if !errors.Is(err, taskanswer.ErrResolve) {
		t.Fatalf("err = %v, want ErrResolve", err)
	}
	if m := e.last(t, "t5"); m.MessageKind != persistence.TaskMessageKindAnswer {
		t.Fatalf("the answer row is written before the resolve: %+v", m)
	}
}
