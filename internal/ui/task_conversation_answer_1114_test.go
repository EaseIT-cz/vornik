package ui

// GitHub #1114 part 2 (push design, amendment 2026-12-15, change 1): the
// console answer moved onto taskanswer. Three behaviours change, and only
// these: an answer is cut to 64 KiB; a failed resolve stops with
// answer-failed (it used to resume a task whose checkpoint stayed open);
// a transition database error shows answer-failed (it used to read as a
// lost race, checkpoint-stale).

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

func answer1114(t *testing.T, msgRepo *uiTcStubMsgRepo, transition func() (bool, error), content string) (string, int) {
	t.Helper()
	calls := 0
	taskRepo := &mocks.MockTaskRepository{
		TransitionConditionalFunc: func(context.Context, string, []persistence.TaskStatus, persistence.TaskStatus, persistence.TransitionOpts) (bool, error) {
			calls++
			return transition()
		},
	}
	srv := NewServer(WithTaskRepository(taskRepo), WithTaskMessageRepository(msgRepo))
	open := "cp1"
	task := &persistence.Task{ID: "t1", Status: persistence.TaskStatusAwaitingInput, OpenCheckpointID: &open}
	form := url.Values{"checkpoint_id": {"cp1"}, "content": {content}}
	req := httptest.NewRequest("POST", "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return srv.uiAnswerCheckpoint(context.Background(), task, req), calls
}

func TestUIAnswerCheckpoint1114_AFailedResolveStopsBeforeTheResume(t *testing.T) {
	msgs := &uiTcStubMsgRepo{resolveErr: errors.New("disk full")}
	got, calls := answer1114(t, msgs, func() (bool, error) { return true, nil }, "yes")
	if got != "answer-failed" || calls != 0 {
		t.Fatalf("notice %q, transitions %d; want answer-failed and no resume", got, calls)
	}
	if len(msgs.inserts) != 1 {
		t.Fatalf("the answer row is written before the resolve: %d rows", len(msgs.inserts))
	}
}

func TestUIAnswerCheckpoint1114_ATransitionErrorIsNotALostRace(t *testing.T) {
	got, _ := answer1114(t, &uiTcStubMsgRepo{}, func() (bool, error) { return false, errors.New("db gone") }, "yes")
	if got != "answer-failed" {
		t.Fatalf("notice %q, want answer-failed", got)
	}
	got, _ = answer1114(t, &uiTcStubMsgRepo{}, func() (bool, error) { return false, nil }, "yes")
	if got != "checkpoint-stale" {
		t.Fatalf("a lost race: notice %q, want checkpoint-stale", got)
	}
}

func TestUIAnswerCheckpoint1114_AnAnswerIsCutAt64KiB(t *testing.T) {
	msgs := &uiTcStubMsgRepo{}
	if got, _ := answer1114(t, msgs, func() (bool, error) { return true, nil }, strings.Repeat("ab ", 30*1024)); got != "answer-sent" {
		t.Fatalf("notice %q", got)
	}
	if n := len(msgs.inserts[0].Content); n > 64*1024 {
		t.Fatalf("content %d bytes, want at most 65536", n)
	}
}
