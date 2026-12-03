package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #989 (GDPR design §4.27.2 item 3). Found at review (the design
// sweep), observable at integration (these handlers): the console showed
// transcript rows under an Art 18 restriction with nothing to say so. The
// marks come from the real restriction screen over SQLite.
func TestRestrictionMarks989_TheChatAuditPageMarksARestrictedTurn(t *testing.T) {
	db := sqlitetest.Memory(t)
	repo := &fakeChatAudit{rows: []*persistence.ChatAuditEntry{
		{ID: "chat_r", ChatID: "555", ProjectID: "p1", UserMessage: "restricted turn", Timestamp: time.Now()},
		{ID: "chat_ok", ChatID: "777", ProjectID: "p1", UserMessage: "ordinary turn", Timestamp: time.Now()},
	}}
	srv := NewServer(WithAdminChatAuditRepository(repo), WithRestrictionMarks(persistence.NewSQLRestrictionScreen(db.DB)))
	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.AdminChatAudit(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d", rec.Code)
		}
		return rec.Body.String()
	}
	if strings.Contains(get("/admin/chat-audit"), "restricted (Art 18)") {
		t.Fatal("nothing is restricted yet")
	}
	sqlitetest.RestrictRow(t, db.DB, "chat_audit_log", "chat_r", "p1")
	body := get("/admin/chat-audit")
	if n := strings.Count(body, ">restricted (Art 18)<"); n != 1 {
		t.Fatalf("one turn is marked, got %d marks", n)
	}
	if !strings.Contains(body, "restricted turn") {
		t.Fatal("the operator still reads the restricted turn")
	}
	if !strings.Contains(get("/admin/chat-audit?id=chat_r"), "Turn detail") {
		t.Fatal("the drill-down renders")
	}
}

func TestRestrictionMarks989_TheTaskConversationMarksARestrictedMessage(t *testing.T) {
	db := sqlitetest.Memory(t)
	repo := &extendedMessageRepo{msgs: []*persistence.TaskMessage{
		{ID: "m_r", TaskID: "t1", Content: "restricted"},
		{ID: "m_ok", TaskID: "t1", Content: "ordinary"},
	}}
	sqlitetest.RestrictRow(t, db.DB, "task_messages", "m_r", "p1")
	srv := NewServer(WithTaskMessageRepository(repo), WithRestrictionMarks(persistence.NewSQLRestrictionScreen(db.DB)))
	got := srv.loadConversationView(context.Background(), &persistence.Task{ID: "t1", Status: persistence.TaskStatusCompleted})
	if len(got.Messages) != 2 || !got.Restricted["m_r"] || got.Restricted["m_ok"] {
		t.Fatalf("messages %d, marks %v", len(got.Messages), got.Restricted)
	}
	// No marker wired: rows shown, nothing marked.
	plain := NewServer(WithTaskMessageRepository(repo)).loadConversationView(context.Background(), &persistence.Task{ID: "t1", Status: persistence.TaskStatusCompleted})
	if len(plain.Messages) != 2 || plain.Restricted != nil {
		t.Fatalf("without a marker: messages %d, marks %v", len(plain.Messages), plain.Restricted)
	}
}

// The task page renders the mark beside a restricted message only.
func TestRestrictionMarks989_TheTaskPageRendersTheMark(t *testing.T) {
	body := renderTaskDetailBody(t, TaskDetailData{
		Task: &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusCompleted},
		Conversation: TaskConversationView{
			Enabled: true,
			Messages: []*persistence.TaskMessage{
				{ID: "m_r", TaskID: "t1", AuthorKind: persistence.TaskMessageAuthorOperator, MessageKind: persistence.TaskMessageKindMessage, Content: "restricted note", CreatedAt: time.Now()},
				{ID: "m_ok", TaskID: "t1", AuthorKind: persistence.TaskMessageAuthorLead, MessageKind: persistence.TaskMessageKindMessage, Content: "ordinary note", CreatedAt: time.Now().Add(time.Hour)},
			},
			Restricted: map[string]bool{"m_r": true},
		},
	})
	if n := strings.Count(body, ">restricted (Art 18)<"); n != 1 {
		t.Fatalf("one message is marked, got %d", n)
	}
	if i, j := strings.Index(body, ">restricted (Art 18)<"), strings.LastIndex(body, "restricted note"); i < 0 || j < i {
		t.Fatal("the mark sits on the restricted message, before its text")
	}
}
