package repotest

import (
	"context"
	"errors"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// RunTaskChatMessageSuite pins the record of messages about tasks (GitHub
// #1382). Both tasks must exist; deleteTask removes the first one.
func RunTaskChatMessageSuite(t *testing.T, repo persistence.TaskChatMessageRepository, task, other string, deleteTask func()) {
	t.Helper()
	ctx := context.Background()
	question := persistence.TaskChatMessage{Channel: "slack", Chat: "T1/C1", MessageID: "1700000000.000200", TaskID: task, CheckpointID: "cp", ToTask: true}
	inThread := persistence.TaskChatMessage{Channel: "slack", Chat: "T1/C1", MessageID: "1700000000.000300", Thread: "1700000000.000100", TaskID: other}
	later := inThread
	later.MessageID, later.TaskID = "1700000000.000400", task
	for _, m := range []persistence.TaskChatMessage{question, later, inThread, question} {
		if err := repo.Remember(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := repo.Get(ctx, "slack", "T1/C1", question.MessageID); err != nil || *got != question {
		t.Fatalf("%+v (%v)", got, err)
	}
	for _, key := range [][3]string{{"telegram", "T1/C1", question.MessageID}, {"slack", "T1/C2", question.MessageID}, {"slack", "T1/C1", "1"}} {
		if got, err := repo.Get(ctx, key[0], key[1], key[2]); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("%v: %+v (%v)", key, got, err)
		}
	}
	if got, err := repo.LastInThread(ctx, "slack", "T1/C1", inThread.Thread); err != nil || *got != later {
		t.Fatalf("the newest message of the thread: %+v (%v)", got, err)
	}
	AssertMiss(t, "TaskChatMessageRepository.Get", func() (*persistence.TaskChatMessage, error) { return repo.Get(ctx, "slack", "T1/C1", "none") })
	AssertMiss(t, "TaskChatMessageRepository.LastInThread", func() (*persistence.TaskChatMessage, error) { return repo.LastInThread(ctx, "slack", "T1/C1", "none") })
	if got, err := repo.LastInThread(ctx, "slack", "T1/C1", ""); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("no thread is no thread: %+v (%v)", got, err)
	}
	deleteTask()
	if got, err := repo.Get(ctx, "slack", "T1/C1", question.MessageID); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("a row outlived its task: %+v (%v)", got, err)
	}
	if got, err := repo.LastInThread(ctx, "slack", "T1/C1", inThread.Thread); err != nil || *got != inThread {
		t.Fatalf("the other task's row: %+v (%v)", got, err)
	}
}
