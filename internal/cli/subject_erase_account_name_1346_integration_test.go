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

// GitHub #1346, found in review 2026-12-25 and visible to an operator who runs
// `vornikctl subject erase`: the account kept the erased person's name. Drives
// the command's own steps on Postgres, as subject_erase_twice does.
func TestSubjectErase_ReplacesTheAccountName(t *testing.T) {
	ctx := context.Background()
	db := dbcovOpen(t)
	repo := postgres.NewDataSubjectRepository(db)
	subj, _, _, reqID := seedEraseTwiceSubject(ctx, t, db, repo, "name", false)
	account := fmt.Sprintf("usr-1346-%d", time.Now().UnixNano())
	signIn := account + "-slack"
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id, display_name, created_at) VALUES ($1, 'Anna Twice', NOW())`, account); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, account) })
	if _, err := db.ExecContext(ctx, `INSERT INTO user_identities (id, user_id, channel, external_id, display, created_at)
		VALUES ($1, $2, 'slack', $1, 'Anna Twice', NOW())`, signIn, account); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddLink(ctx, subj, datasubject.Link{Table: datasubject.TableUserIdentities, RowID: signIn,
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain,
		Exclusivity: datasubject.ExclusiveRow}); err != nil {
		t.Fatal(err)
	}
	req, err := repo.GetRequest(ctx, reqID)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := buildErasurePlan(ctx, repo, req)
	if err != nil {
		t.Fatal(err)
	}
	name := func() (s string) {
		if err := db.QueryRowContext(ctx, `SELECT display_name FROM users WHERE id = $1`, account).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	preview := captureRunOutput(t, func() { printErasurePlan(plan) })
	if !strings.Contains(preview, "1 account name(s)") || !strings.Contains(preview, "the account's name is replaced") {
		t.Fatalf("preview:\n%s", preview)
	}
	if got := name(); got != "Anna Twice" {
		t.Fatalf("the preview wrote: %q", got)
	}
	res, after, err := eraseOnce(ctx, t, db, repo, reqID)
	if err != nil || after.State != datasubject.StateActioned {
		t.Fatalf("erase: %v, request %s, deferred %+v, failed %+v", err, after.State, res.Deferred, res.Failed)
	}
	if got := name(); got != datasubject.ErasedAccountName {
		t.Fatalf("the account still reads %q", got)
	}
	if out := captureRunOutput(t, func() { printErasureResult(res) }); !strings.Contains(out, "NAME REPLACED  account "+account) {
		t.Fatalf("output:\n%s", out)
	}
	report, _, err := repo.GetRequestReport(ctx, reqID)
	if err != nil || !strings.Contains(report, datasubject.NarrativeAccountNameReplaced) {
		t.Fatalf("stored report misses the account's name: %v\n%s", err, report)
	}
}
