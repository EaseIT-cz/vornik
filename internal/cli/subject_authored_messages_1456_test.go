package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1456: the report a person received did not hold the messages they had
// written in a colleague's task. Found at production (counts on a live
// installation); this reads the report `vornikctl subject export` hands over.
func TestSubjectExport1456_HoldsTheMessagesInOtherPeoplesTasks(t *testing.T) {
	db := sqlitetest.File(t, "export-1456.db")
	repo := sqlite.NewDataSubjectRepository(db.DB)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const at = "2026-12-20T10:00:00.000000Z"
	exec(`INSERT INTO tasks (id, project_id, status, created_by_actor, created_at, updated_at) VALUES ('t-bob', 'p', 'COMPLETED', 'user:bob', ?, ?)`, at, at)
	for id, m := range map[string][3]any{
		"m-jane":   {"operator", "console:jane", "please add the JANE-WORDS"},
		"m-bob":    {"operator", "console:bob", "fine, BOB-WORDS"},
		"m-nobody": {"operator", nil, "NOBODY-WORDS"},
	} {
		exec(`INSERT INTO task_messages (id, task_id, author_kind, author_id, message_kind, content, created_at) VALUES (?, 't-bob', ?, ?, 'message', ?, ?)`,
			id, m[0], m[1], m[2], at)
	}
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: "ds_jane", DisplayName: "Jane Example"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddIdentifier(ctx, "ds_jane", datasubject.Identifier{Kind: datasubject.KindUserID, Value: "jane",
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	req := datasubject.Request{ID: "dsr_1456", SubjectID: "ds_jane", Kind: datasubject.RequestAccess, State: datasubject.StateOpen, OpenedAt: now}
	if err := repo.CreateRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := req.Verify("operator", "authenticated session", now); err != nil {
		t.Fatal(err)
	}
	_, _, blob, _, err := assembleSubjectExport(ctx, repo, req, nil)
	if err != nil {
		t.Fatal(err)
	}
	report := string(blob)
	if !strings.Contains(report, "JANE-WORDS") {
		t.Errorf("her message in Bob's task is not in her report")
	}
	for _, other := range []string{"BOB-WORDS", "NOBODY-WORDS"} {
		if strings.Contains(report, other) {
			t.Errorf("her report holds %s", other)
		}
	}
	if !strings.Contains(report, "1 message(s) that people wrote in tasks of this installation are stored without a known author") {
		t.Errorf("the report does not say that a message has no author")
	}
}
