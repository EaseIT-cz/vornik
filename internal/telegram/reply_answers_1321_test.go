package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/taskreply"
)

// GitHub #1321 (found by review, 2026-12-24): a typed Telegram reply answered a
// question on a path of its own, without the checks the buttons have.

// replyBot is a bot whose sent texts are recorded, over a task that waits on cp.
func replyBot(t *testing.T, cp *persistence.TaskMessage, transition bool) (*Bot, *checkpointAwareMsgRepo, *[]string, *bool) {
	t.Helper()
	moved := false
	repo := &checkpointAwareMsgRepo{fakeMsgRepoForRoute: &fakeMsgRepoForRoute{}, checkpoint: cp}
	b, _ := newTestBotForRouteReply(t, &mocks.MockTaskRepository{
		GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
			return &persistence.Task{ID: id, ProjectID: "p1", Status: persistence.TaskStatusAwaitingInput, OpenCheckpointID: &cp.ID, MaxAttempts: 3}, nil
		},
		TransitionConditionalFunc: func(context.Context, string, []persistence.TaskStatus, persistence.TaskStatus, persistence.TransitionOpts) (bool, error) {
			moved = true
			return transition, nil
		},
	}, repo.fakeMsgRepoForRoute)
	b.taskMessageRepo = repo
	b.taskNotices = &taskreply.Notices{Store: memTaskMessages{}}
	texts := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var sent SendMessageRequest
		_ = json.Unmarshal(body, &sent)
		*texts = append(*texts, sent.Text)
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":77}}`))
	}))
	t.Cleanup(srv.Close)
	b.baseURL = srv.URL
	return b, repo, texts, &moved
}

func TestReply_1321_ABudgetQuestionIsNotAnsweredFromChat(t *testing.T) {
	b, repo, texts, moved := replyBot(t, &persistence.TaskMessage{
		ID: "cp-1", Metadata: []byte(`{"kind":"decision","decision":{"kind":"budget"},"options":[{"id":"increase"}]}`),
	}, true)
	if _, err := b.routeReplyToTask(context.Background(), &Message{ChatID: 1, UserID: 1, Text: "increase"}, "task-1"); err != nil {
		t.Fatal(err)
	}
	if len(repo.inserts) != 0 || *moved {
		t.Errorf("inserts=%d moved=%v: the task would run again and stop at the same question", len(repo.inserts), *moved)
	}
	if len(*texts) != 1 || !strings.Contains((*texts)[0], "web UI") {
		t.Errorf("the person is not told where to decide: %q", *texts)
	}
}

func TestReply_1321_AStrangersReplyIsNotAnAnswer(t *testing.T) {
	b, repo, texts, moved := replyBot(t, &persistence.TaskMessage{ID: "cp-1", Metadata: []byte(`{"kind":"decision","options":[{"id":"a"}]}`)}, true)
	if _, err := b.routeReplyToTask(context.Background(), &Message{ChatID: 1, UserID: 2, Text: "a"}, "task-1"); err != nil {
		t.Fatal(err)
	}
	if len(repo.inserts) != 0 || *moved || len(*texts) != 1 || !strings.Contains((*texts)[0], "not authorized") {
		t.Errorf("inserts=%d moved=%v texts=%q", len(repo.inserts), *moved, *texts)
	}
}

func TestReply_1321_TheSecondOfTwoAnswersIsToldSo(t *testing.T) {
	b, repo, texts, _ := replyBot(t, &persistence.TaskMessage{ID: "cp-1", Metadata: []byte(`{"kind":"decision","options":[{"id":"a","label":"Roman"}]}`)}, false)
	if _, err := b.routeReplyToTask(context.Background(), &Message{ChatID: 1, UserID: 1, Text: "Roman, but in white"}, "task-1"); err != nil {
		t.Fatal(err)
	}
	if len(*texts) != 1 || !strings.Contains((*texts)[0], "already") {
		t.Errorf("got %q", *texts)
	}
	// The words are kept as written, with the structured choice beside them.
	if len(repo.inserts) != 1 || repo.inserts[0].Content != "Roman, but in white" {
		t.Fatalf("inserts: %+v", repo.inserts)
	}
	for _, want := range []string{`"choice":"a"`, `"source":"telegram"`, `"chat_id":1`} {
		if !strings.Contains(string(repo.inserts[0].Metadata), want) {
			t.Errorf("metadata %s lacks %s", repo.inserts[0].Metadata, want)
		}
	}
}

// A reply to a question notice went to the general chat: only completion and
// failure notices were remembered.
func TestReply_1321_AQuestionNoticeIsRemembered(t *testing.T) {
	for name, buttons := range map[string][][]conversation.MessageButton{
		"with buttons": {{{Label: "Roman", CallbackData: "steer:c:task-1:0"}}},
		"text only":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			b, _, _, _ := replyBot(t, &persistence.TaskMessage{ID: "cp-1"}, true)
			ch := &Channel{bot: b}
			if _, err := ch.Send(context.Background(), conversation.ChannelMessage{
				SessionID: "1", Text: "Which one?", Buttons: buttons,
				ChannelSpecific: map[string]string{conversation.ChannelSpecificTaskID: "task-1", conversation.ChannelSpecificProjectID: "p1"},
			}); err != nil {
				t.Fatal(err)
			}
			if got, err := b.taskNotices.Find(context.Background(), "telegram", "1", "77"); err != nil || got == nil || got.TaskID != "task-1" || !got.ToTask {
				t.Errorf("recorded %+v (%v)", got, err)
			}
		})
	}
}
