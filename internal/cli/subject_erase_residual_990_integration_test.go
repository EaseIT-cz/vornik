//go:build integration

package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #990 (GDPR design §4.28.2 item 4), at the level an operator reads
// it: a real erasure on Postgres stores a report that names, as residuals,
// the recall query and the autonomy reason that mention the subject, and
// does not name an unrelated row.
func TestSubjectErase_ReportNamesUnlinkableResiduals990(t *testing.T) {
	ctx := context.Background()
	db := dbcovOpen(t)
	repo := postgres.NewDataSubjectRepository(db)
	n := time.Now().UnixNano()
	name := fmt.Sprintf("Ulla Residual%d", n)
	subj, chat, reqID := fmt.Sprintf("ds-res990-%d", n), fmt.Sprintf("chat-res990-%d", n), fmt.Sprintf("req-res990-%d", n)
	mra, ae, other := fmt.Sprintf("mra-990-%d", n), fmt.Sprintf("ae-990-%d", n), fmt.Sprintf("mra-990-other-%d", n)
	const proj = "erase-residual-990"
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: subj, DisplayName: name}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct{ sql, id, text string }{
		{`INSERT INTO chat_audit_log (id, project_id, user_message) VALUES ($1, $2, $3)`, chat, name + ": hello"},
		{`INSERT INTO memory_retrieval_audit (id, project_id, query, retrieved_at) VALUES ($1, $2, $3, NOW())`, mra, "what did " + name + " say"},
		{`INSERT INTO memory_retrieval_audit (id, project_id, query, retrieved_at) VALUES ($1, $2, $3, NOW())`, other, "an unrelated question"},
		{`INSERT INTO autonomy_evaluations (id, project_id, outcome, reason, created_at) VALUES ($1, $2, 'skip', $3, NOW())`, ae, "waiting for " + name},
	} {
		if _, err := db.ExecContext(ctx, q.sql, q.id, proj, q.text); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM chat_audit_log WHERE id = $1`, chat)
		_, _ = db.Exec(`DELETE FROM memory_retrieval_audit WHERE id IN ($1, $2)`, mra, other)
		_, _ = db.Exec(`DELETE FROM autonomy_evaluations WHERE id = $1`, ae)
	})
	if err := repo.AddLink(ctx, subj, datasubject.Link{Table: datasubject.TableChatAuditLog, RowID: chat, ProjectID: proj,
		Source: datasubject.SourceAuthenticated, Confidence: datasubject.ConfidenceCertain, Exclusivity: datasubject.ExclusiveRow}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	req := datasubject.Request{ID: reqID, SubjectID: subj, Kind: datasubject.RequestErasure,
		State: datasubject.StateOpen, OpenedAt: now, ErasureGround: datasubject.GroundObjection}
	if err := repo.CreateRequest(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := req.Verify("operator", "test", now); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveRequest(ctx, req); err != nil {
		t.Fatal(err)
	}

	// The command's erase steps, as runSubjectErase runs them.
	plan, err := buildErasurePlan(ctx, repo, req)
	if err != nil {
		t.Fatal(err)
	}
	deps := &erasureDeps{Repo: repo, DB: db, Cfg: &config.Config{}, Root: t.TempDir()}
	ex, err := newSubjectExecutor(deps, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	res, execErr := ex.Execute(ctx, plan)
	if res == nil {
		t.Fatalf("no result: %v", execErr)
	}
	attachErasureResiduals(ctx, deps, req, plan, res)
	if err := writeErasureReport(ctx, plan, res, &req, repo); err != nil {
		t.Fatal(err)
	}
	blob, _, err := repo.GetRequestReport(ctx, reqID)
	if err != nil {
		t.Fatal(err)
	}
	report := string(blob)
	for _, id := range []string{mra, ae} {
		if !strings.Contains(report, id) {
			t.Errorf("the stored report does not name residual %s", id)
		}
	}
	if strings.Contains(report, other) {
		t.Error("the report names a row that does not mention the subject")
	}
	if !strings.Contains(report, datasubject.NarrativeUnlinkedResidual) {
		t.Error("the subject narrative does not say the residuals remain")
	}
}
