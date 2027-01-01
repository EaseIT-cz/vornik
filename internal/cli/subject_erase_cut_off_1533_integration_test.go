//go:build integration

package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #1533: an erasure that is killed writes no report. Its next run did not find
// the task whose only tie to the person was a chat turn that the first had deleted,
// and said it was complete with her name still there. Found at: review, observed at
// integration. Two triggers stand for the kill: no task can be written, and no report.
func TestSubjectErase1533_FinishesARunThatLeftNoReport(t *testing.T) {
	ctx := context.Background()
	db := dbcovSetup(t)
	t.Setenv("VORNIK_CONFIGS_DIR", t.TempDir())
	repo := postgres.NewDataSubjectRepository(db)
	n := time.Now().UnixNano()
	id := func(p string) string { return fmt.Sprintf("%s-1533-%d", p, n) }
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	subj, req := id("ds"), id("req")
	speaker := fmt.Sprintf("telegram:%d", n)
	exec(`INSERT INTO chat_audit_log (id, chat_id, user_id, project_id, role_used, model, user_message, response) VALUES ($1, $2, $3, 'p1533', 'lead', 'm', 'words', 'an answer')`,
		id("turn"), fmt.Sprint(n), speaker)
	exec(`INSERT INTO tasks (id, project_id, status, payload, chat_turn_id) VALUES ($1, 'p1533', 'COMPLETED', '{"goal":"call Jane Q. Zweistein"}', $2)`, id("task"), id("turn"))
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: subj, DisplayName: "Jane Q. Zweistein"}); err != nil {
		t.Fatal(err)
	}
	for kind, value := range map[string]string{datasubject.KindChannel: speaker, datasubject.KindName: "Jane Q. Zweistein"} {
		if err := repo.AddIdentifier(ctx, subj, datasubject.Identifier{Kind: kind, Value: value,
			Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	r := datasubject.Request{ID: req, SubjectID: subj, Kind: datasubject.RequestErasure, State: datasubject.StateOpen, OpenedAt: now, ErasureGround: datasubject.GroundConsentWithdrawn}
	if err := repo.CreateRequest(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify("operator", "test", now); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveRequest(ctx, r); err != nil {
		t.Fatal(err)
	}
	oldApply, oldYes := subjectEraseApply, subjectEraseYes
	subjectEraseApply, subjectEraseYes = true, true
	defer func() { subjectEraseApply, subjectEraseYes = oldApply, oldYes }()
	erase := func() (string, error) {
		return dbcovCapture(t, func() error { return runSubjectErase(nil, []string{req}) })
	}
	payload := func() (p string) {
		t.Helper()
		if err := db.QueryRow(`SELECT payload::text FROM tasks WHERE id = $1`, id("task")).Scan(&p); err != nil {
			t.Fatal(err)
		}
		return p
	}

	fn := fmt.Sprintf("cut_off_1533_%d", n)
	exec(`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'cut off'; END $$`)
	exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE ON tasks FOR EACH ROW WHEN (OLD.id = '%s') EXECUTE FUNCTION %s()`, fn, id("task"), fn))
	exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE OF report_json ON data_subject_requests FOR EACH ROW WHEN (OLD.id = '%s') EXECUTE FUNCTION %s()`, fn, req, fn))
	lift := func() { _, _ = db.Exec(`DROP FUNCTION IF EXISTS ` + fn + `() CASCADE`) }
	t.Cleanup(lift)

	out, cut := erase()
	if cut == nil || !strings.Contains(payload(), "Zweistein") {
		t.Fatalf("the first run was not cut off: %v\n%s", cut, out)
	}
	var turns int
	if err := db.QueryRow(`SELECT count(*) FROM chat_audit_log WHERE id = $1`, id("turn")).Scan(&turns); err != nil || turns != 0 {
		t.Fatalf("%d turns after the first run (%v), want 0: the test needs the task's tie gone: %v\n%s", turns, err, cut, out)
	}
	lift()

	if out, cut = erase(); cut != nil {
		t.Fatalf("the second run: %v\n%s", cut, out)
	}
	if got := payload(); strings.Contains(got, "Zweistein") {
		t.Errorf("the second run left her name in the task: %s\n%s", got, out)
	}
	scope, err := repo.PersonScope(ctx, subj)
	if err != nil {
		t.Fatal(err)
	}
	if len(scope.Tasks) != 0 {
		t.Errorf("after a run with a report the tasks %v are still taken for unfinished", scope.Tasks)
	}
}
