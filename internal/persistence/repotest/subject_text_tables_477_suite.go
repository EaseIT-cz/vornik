package repotest

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// TextTableSeeder writes the rows the transcript-table search reads, on one
// driver (GitHub #477).
type TextTableSeeder interface {
	// SeedChatTurn writes a chat_audit_log row.
	SeedChatTurn(ctx context.Context, id, projectID, userMessage, response, toolCalls string, at time.Time) error
	// SeedTaskMessage writes a task_messages row and the task it belongs to.
	SeedTaskMessage(ctx context.Context, id, projectID, content string, at time.Time) error
	// Link links subjectID to (table, rowID) with the given source,
	// creating the subject when the driver's foreign keys need it.
	Link(ctx context.Context, subjectID, table, rowID, projectID, source string) error
	// Restrict puts (table, rowID) under an active Art 18 restriction of a
	// new subject; the returned func lifts it.
	Restrict(ctx context.Context, table, rowID, projectID string) (func() error, error)
}

// RunSubjectTextTablesSuite pins the free-text backstop over chat_audit_log
// and task_messages (GitHub #477, GDPR design §4.25) on both drivers: a
// mention in either chat column is found, a row under an active restriction
// is never returned (and is again once lifted), the project filter reaches a
// task message through its task, the row filter is the confirm's re-check,
// the link columns read the row's own table, and LIKE wildcards in the term
// are literals.
//
// see LLD § https://docs.vornik.io §4.25
func RunSubjectTextTablesSuite(t *testing.T, s persistence.SubjectTextSearch, seed TextTableSeeder) {
	t.Helper()
	ctx := context.Background()
	f := seedTextTables(ctx, t, seed)
	find := func(q persistence.SubjectTextQuery) map[string]persistence.SubjectTextMention {
		t.Helper()
		q.SubjectID = f.subject
		got, err := s.FindMentions(ctx, q)
		if err != nil {
			t.Fatalf("FindMentions(%+v): %v", q, err)
		}
		out := map[string]persistence.SubjectTextMention{}
		for _, m := range got {
			if m.Table != q.Table {
				t.Errorf("a %s search returned a %s row", q.Table, m.Table)
			}
			out[m.RowID] = m
		}
		return out
	}
	checkChatMentions(t, find, f)
	checkTaskMentions(t, find, f)
	for _, lift := range f.lifts {
		if err := lift(); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := find(persistence.SubjectTextQuery{Table: persistence.TextTableChatAuditLog, Term: f.marker, Limit: 50})[f.ids["chatRestr"]]; !ok {
		t.Error("after the lift the chat turn must be searchable again")
	}
	if _, ok := find(persistence.SubjectTextQuery{Table: persistence.TextTableTaskMessages, Term: f.marker, Limit: 50})[f.ids["taskRestr"]]; !ok {
		t.Error("after the lift the task message must be searchable again")
	}
	if _, err := s.FindMentions(ctx, persistence.SubjectTextQuery{SubjectID: f.subject, Table: "users", Term: f.marker}); err == nil {
		t.Error("a table outside the backstop must be refused")
	}
}

// textTablesFixture is what seedTextTables wrote.
type textTablesFixture struct {
	subject, marker, projA string
	ids                    map[string]string
	lifts                  []func() error
}

func seedTextTables(ctx context.Context, t *testing.T, seed TextTableSeeder) textTablesFixture {
	t.Helper()
	projA, projB := uniqueID("proj"), uniqueID("proj")
	f := textTablesFixture{subject: uniqueID("ds"), marker: strings.ReplaceAll(uniqueID("Ygritte"), ".", ""), projA: projA, ids: map[string]string{}}
	other := uniqueID("ds")
	base := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	marker := f.marker
	chats := []struct{ key, project, user, resp, calls string }{
		{"chatUser", projA, "I met " + strings.ToUpper(marker) + " today", "noted", "[]"},
		{"chatResp", projA, "who called?", "It was " + marker + ".", "[]"},
		{"chatNone", projA, "nothing", "nothing", "[]"},
		{"chatRestr", projA, "restricted " + marker, "", "[]"},
		{"chatB", projB, marker + " in another project", "", "[]"},
		{"chatWild", projA, "literal 100%_" + marker, "", "[]"},
		// GitHub #1399: named only in what the assistant passed to a tool, the
		// second time with the letters escaped, as some models write them.
		{"chatCall", projA, "remember it", "done", `[{"name":"remember","arguments":"{\"content\":\"call ` + marker + `\"}"}]`},
		{"chatEsc", projA, "remember it", "done", `[{"name":"remember","arguments":"{\"content\":\"call Zo\\u00eb ` + marker + `\"}"}]`},
	}
	for i, c := range chats {
		f.ids[c.key] = uniqueID(c.key)
		if err := seed.SeedChatTurn(ctx, f.ids[c.key], c.project, c.user, c.resp, c.calls, at(i)); err != nil {
			t.Fatalf("seed %s: %v", c.key, err)
		}
	}
	tasks := []struct{ key, project, content string }{
		{"taskHit", projA, "Please email " + marker + " the invoice"},
		{"taskRestr", projA, "restricted task note on " + marker},
		{"taskB", projB, "project B note on " + marker},
	}
	for i, m := range tasks {
		f.ids[m.key] = uniqueID(m.key)
		if err := seed.SeedTaskMessage(ctx, f.ids[m.key], m.project, m.content, at(10+i)); err != nil {
			t.Fatalf("seed %s: %v", m.key, err)
		}
	}
	for _, l := range []struct{ subject, table, row, source string }{
		{f.subject, "chat_audit_log", f.ids["chatUser"], "operator_asserted"},
		{other, "chat_audit_log", f.ids["chatUser"], "kg_extraction"},
		// A link of the same id in ANOTHER table must not count for this one.
		{f.subject, "project_memory_chunks", f.ids["chatResp"], "operator_asserted"},
	} {
		if err := seed.Link(ctx, l.subject, l.table, l.row, projA, l.source); err != nil {
			t.Fatal(err)
		}
	}
	for table, key := range map[string]string{"chat_audit_log": "chatRestr", "task_messages": "taskRestr"} {
		lift, err := seed.Restrict(ctx, table, f.ids[key], projA)
		if err != nil {
			t.Fatal(err)
		}
		f.lifts = append(f.lifts, lift)
	}
	return f
}

func checkChatMentions(t *testing.T, find func(persistence.SubjectTextQuery) map[string]persistence.SubjectTextMention, f textTablesFixture) {
	t.Helper()
	chat := find(persistence.SubjectTextQuery{Table: persistence.TextTableChatAuditLog, Term: f.marker, Limit: 50})
	for _, k := range []string{"chatUser", "chatResp", "chatB", "chatWild", "chatCall", "chatEsc"} {
		if _, ok := chat[f.ids[k]]; !ok {
			t.Errorf("chat search missed %s", k)
		}
	}
	for _, k := range []string{"chatNone", "chatRestr"} {
		if _, ok := chat[f.ids[k]]; ok {
			t.Errorf("chat search returned %s", k)
		}
	}
	if m := chat[f.ids["chatResp"]]; !strings.Contains(m.Content, f.marker) {
		t.Errorf("a match in the response column must carry the response as its text, got %q", m.Content)
	}
	esc := find(persistence.SubjectTextQuery{Table: persistence.TextTableChatAuditLog, Term: "Zoë " + f.marker, Limit: 50})
	if m, ok := esc[f.ids["chatEsc"]]; !ok || len(esc) != 1 || !strings.Contains(m.Content, "Zoë "+f.marker) {
		t.Errorf("a name with escaped letters in a tool call: %+v", esc)
	}
	if m := chat[f.ids["chatUser"]]; m.LinkedHereSource != "operator_asserted" || m.OtherSubjects != 1 || m.ProjectID != f.projA {
		t.Errorf("chat link columns %+v", m)
	}
	if m := chat[f.ids["chatResp"]]; m.LinkedHereSource != "" || m.OtherSubjects != 0 {
		t.Errorf("a link in another table counted for a chat row: %+v", m)
	}
	if got := find(persistence.SubjectTextQuery{Table: persistence.TextTableChatAuditLog, Term: "100%_" + f.marker, Limit: 50}); len(got) != 1 {
		t.Errorf("LIKE wildcards in the term must be literals: %d rows", len(got))
	}
}

func checkTaskMentions(t *testing.T, find func(persistence.SubjectTextQuery) map[string]persistence.SubjectTextMention, f textTablesFixture) {
	t.Helper()
	task := find(persistence.SubjectTextQuery{Table: persistence.TextTableTaskMessages, Term: f.marker, ProjectID: f.projA, Limit: 50})
	if _, ok := task[f.ids["taskHit"]]; !ok || len(task) != 1 {
		t.Errorf("task search in project A: %v (want only taskHit)", mentionKeys(task))
	}
	if m := task[f.ids["taskHit"]]; m.ProjectID != f.projA || !strings.Contains(m.Content, f.marker) || m.CreatedAt == "" {
		t.Errorf("task mention %+v", m)
	}
	one := find(persistence.SubjectTextQuery{Table: persistence.TextTableTaskMessages, Term: f.marker, RowID: f.ids["taskB"], Limit: 1})
	if _, ok := one[f.ids["taskB"]]; !ok || len(one) != 1 {
		t.Errorf("the row filter (the confirm's re-check): %v", mentionKeys(one))
	}
	if got := find(persistence.SubjectTextQuery{Table: persistence.TextTableTaskMessages, Term: f.marker, RowID: f.ids["taskRestr"], Limit: 1}); len(got) != 0 {
		t.Error("the re-check returned a restricted task message")
	}
}

func mentionKeys(m map[string]persistence.SubjectTextMention) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// DocumentSeeder writes extracted_documents rows (GitHub #477).
type DocumentSeeder interface {
	TextTableSeeder
	// SeedExtractedDocument writes an extracted_documents row with the given
	// status ("OK" for a usable extraction).
	SeedExtractedDocument(ctx context.Context, id, projectID, status, storagePath, outlineJSON string, totalBytes int64, at time.Time) error
}

// RunSubjectDocumentListSuite pins the SQL half of the extracted-document
// scan (GitHub #477, design §4.25.2 item 3): the newest usable documents of
// the project that are not under an active restriction, the count in scope
// (the denominator), the row filter of a confirm's re-check, and the link
// columns read from extracted_documents.
func RunSubjectDocumentListSuite(t *testing.T, s persistence.SubjectDocumentList, seed DocumentSeeder) {
	t.Helper()
	ctx := context.Background()
	projA, projB := uniqueID("proj"), uniqueID("proj")
	subject := uniqueID("ds")
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	ids := map[string]string{}
	docs := []struct{ key, project, status string }{
		{"old", projA, "OK"}, {"new", projA, "OK"}, {"failed", projA, "FAILED"}, {"restr", projA, "OK"}, {"other", projB, "OK"},
	}
	for i, d := range docs {
		ids[d.key] = uniqueID("doc-" + d.key)
		if err := seed.SeedExtractedDocument(ctx, ids[d.key], d.project, d.status, "/store/"+ids[d.key],
			`[{"section_id":"s1","title":"One","depth":0,"text_bytes":10}]`, 10, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("seed %s: %v", d.key, err)
		}
	}
	if err := seed.Link(ctx, subject, "extracted_documents", ids["old"], projA, "operator_asserted"); err != nil {
		t.Fatal(err)
	}
	lift, err := seed.Restrict(ctx, "extracted_documents", ids["restr"], projA)
	if err != nil {
		t.Fatal(err)
	}
	got, inScope, err := s.ListDocuments(ctx, persistence.SubjectDocumentQuery{SubjectID: subject, ProjectID: projA, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if inScope != 2 || len(got) != 2 || got[0].ID != ids["new"] || got[1].ID != ids["old"] {
		t.Fatalf("in scope %d, docs %+v (want new then old; failed, restricted and project B out of scope)", inScope, got)
	}
	if got[1].LinkedHereSource != "operator_asserted" || got[0].LinkedHereSource != "" || got[1].StoragePath != "/store/"+ids["old"] ||
		!strings.Contains(got[1].Outline, `"s1"`) || got[1].TotalTextBytes != 10 || got[1].ProjectID != projA {
		t.Errorf("document columns %+v", got[1])
	}
	one, inScope, err := s.ListDocuments(ctx, persistence.SubjectDocumentQuery{SubjectID: subject, ProjectID: projA, Limit: 1})
	if err != nil || len(one) != 1 || inScope != 2 {
		t.Errorf("the limit caps the rows, not the count: %d rows, %d in scope, %v", len(one), inScope, err)
	}
	if r, _, err := s.ListDocuments(ctx, persistence.SubjectDocumentQuery{SubjectID: subject, DocumentID: ids["restr"], Limit: 1}); err != nil || len(r) != 0 {
		t.Errorf("the re-check returned a restricted document: %v %v", r, err)
	}
	if err := lift(); err != nil {
		t.Fatal(err)
	}
	if r, _, err := s.ListDocuments(ctx, persistence.SubjectDocumentQuery{SubjectID: subject, DocumentID: ids["restr"], Limit: 1}); err != nil || len(r) != 1 {
		t.Errorf("after the lift the document must be listed again: %v %v", r, err)
	}
}
