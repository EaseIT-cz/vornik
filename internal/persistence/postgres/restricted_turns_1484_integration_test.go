//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1484: a chat turn whose transaction began before the restriction and
// commits after it was read is in neither the scan nor the check at the write.
// The restriction must wait for it.
func TestRestriction1484_WaitsForATurnBeingWritten(t *testing.T) {
	db := newIntegrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	n := time.Now().UnixNano()
	id := func(p string) string { return fmt.Sprintf("%s-%d", p, n) }
	repo := NewDataSubjectRepository(db.DB)
	if err := repo.CreateSubject(ctx, datasubject.Subject{ID: id("ds"), DisplayName: "Jane Doe"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddIdentifier(ctx, id("ds"), datasubject.Identifier{Kind: datasubject.KindUserID, Value: id("jane"),
		Source: datasubject.SourceOperatorAsserted, Confidence: datasubject.ConfidenceCertain}); err != nil {
		t.Fatal(err)
	}
	if err := repo.CreateRequest(ctx, datasubject.Request{ID: id("dsr"), SubjectID: id("ds"), Kind: datasubject.RequestRestriction,
		State: datasubject.StateVerified, OpenedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := NewChatAuditRepository(tx).Insert(ctx, &persistence.ChatAuditEntry{ID: id("c"), ChatID: "web-chat:" + id("s"),
		UserID: "user:" + id("jane"), ProjectID: "p1484", UserMessage: "words"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- repo.CreateRestriction(ctx, datasubject.Restriction{ID: id("dsx"), SubjectID: id("ds"), RequestID: id("dsr"),
			Ground: datasubject.RestrictLegalClaims, RestrictedBy: "op", RestrictedAt: time.Now()})
	}()
	for waiting := false; !waiting; {
		select {
		case err := <-done:
			t.Fatalf("the restriction did not wait for the turn (%v)", err)
		case <-time.After(20 * time.Millisecond):
		}
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted AND relation = 'chat_audit_log'::regclass)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if withheld, err := persistence.LinkedRowRestricted(ctx, db.DB, "chat_audit_log", id("c")); err != nil || !withheld {
		t.Errorf("the turn is still in use (%v)", err)
	}
}
