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

// GitHub #1484: the report a person received held none of their chats with the
// assistant, and did not say so. Found by review; this reads the report
// `vornikctl subject export` hands over.
func TestSubjectExport1484_HoldsTheirOwnChats(t *testing.T) {
	db := sqlitetest.File(t, "export-1484.db")
	repo := sqlite.NewDataSubjectRepository(db.DB)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const at = "2026-12-20T10:00:00.000000Z"
	for id, m := range map[string][4]string{
		"c-web":     {"web-chat:member@jane#p:c", "user:jane", "lead", "JANE-WEB"},
		"c-group":   {"-100", "telegram:42", "lead", "JANE-GROUP"},
		"c-bob":     {"-100", "telegram:43", "lead", "BOB-GROUP"},
		"c-git":     {"github:o/r#issues/1", "github:42", "lead", "GIT-42"},
		"c-browser": {"web-chat:x", "web-chat:cookie", "lead", "NOBODY-WEB"},
		"c-model":   {"api:curl", "", "external_api", "MODEL-CALL"},
		"c-mission": {"", "", "lead", "MISSION-TURN"},
	} {
		exec(`INSERT INTO chat_audit_log (id, ts, chat_id, user_id, project_id, role_used, model, user_message, response) VALUES (?, ?, ?, ?, 'p', ?, 'm', ?, 'an answer')`,
			id, at, m[0], m[1], m[2], m[3])
	}
	exec(`INSERT INTO operator_profile (operator_id, notes, created_at, updated_at) VALUES ('account:jane', 'JANE-NOTES', ?, ?), ('account:bob', 'BOB-NOTES', ?, ?)`, at, at, at, at)
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: "ds_jane", DisplayName: "Jane Example"}); err != nil {
		t.Fatal(err)
	}
	for kind, value := range map[string]string{datasubject.KindUserID: "jane", datasubject.KindChannel: "telegram:42"} {
		if err := repo.AddIdentifier(ctx, "ds_jane", datasubject.Identifier{Kind: kind, Value: value,
			Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	req := datasubject.Request{ID: "dsr_1484", SubjectID: "ds_jane", Kind: datasubject.RequestAccess, State: datasubject.StateOpen, OpenedAt: now}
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
	for _, want := range []string{"JANE-WEB", "JANE-GROUP", "JANE-NOTES",
		"1 chat message(s) of this installation are stored without a known writer",
		"1 call(s) to the model endpoint of this installation are stored without their caller",
		"A chat identity that nobody recorded for them is not searched", "model calls of your missions"} {
		if !strings.Contains(report, want) {
			t.Errorf("the report does not hold %q", want)
		}
	}
	for _, other := range []string{"BOB-GROUP", "GIT-42", "NOBODY-WEB", "MODEL-CALL", "MISSION-TURN", "BOB-NOTES"} {
		if strings.Contains(report, other) {
			t.Errorf("her report holds %s", other)
		}
	}
}
