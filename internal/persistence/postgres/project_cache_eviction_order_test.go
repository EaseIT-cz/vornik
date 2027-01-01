package postgres

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"vornik.io/vornik/internal/persistence"
)

// expectWipeStatements expects, in order, every statement the Postgres wipe
// runs for project "p1": one per listed table, plus the scrub of a
// partly-wiped table's kept rows (archival design section J, GitHub #370).
func expectWipeStatements(mock sqlmock.Sqlmock) {
	for _, d := range persistence.ProjectRunDeletes(true) { // before the runs go (GitHub #1450, #1475)
		mock.ExpectExec(regexp.QuoteMeta(d.SQL)).WithArgs("p1").WillReturnResult(sqlmock.NewResult(0, 1))
	}
	for _, tb := range persistence.ProjectDataTablesFor(true) {
		for _, stmt := range persistence.ProjectDataStatements(tb, "$1") {
			mock.ExpectExec(regexp.QuoteMeta(stmt)).
				WithArgs("p1").
				WillReturnResult(sqlmock.NewResult(0, 1))
		}
	}
}

// expectStepTexts expects what comes before the transaction: no outcome row of
// the project, then its steps' shared texts (GitHub #1475).
func expectStepTexts(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(`SELECT MAX\(id\) FROM .*execution_step_outcomes`).WithArgs("p1", "").
		WillReturnRows(sqlmock.NewRows([]string{"max"}).AddRow(nil))
	mock.ExpectExec(`DELETE FROM step_prompts WHERE hash IN`).WithArgs("p1").WillReturnResult(sqlmock.NewResult(0, 1))
}

// expectNoRestriction expects what opens the transaction: new restrictions wait,
// and none is in force (GitHub #1494).
func expectNoRestriction(mock sqlmock.Sqlmock) {
	mock.ExpectExec(`LOCK TABLE data_subject_restrictions IN SHARE MODE`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM data_subject_restrictions`).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
}

// The cache evictor must run INSIDE the wipe's transaction and BEFORE any
// DELETE. The keys it needs are derived from the chunks' own source_name and
// content, so after the DELETE there is nothing left to compute them from —
// an evictor that ran last would find no rows and evict nothing, silently.
//
// sqlmock's expectations are ORDERED, so the evictor's own statement standing
// first is the assertion.
//
// Covered here rather than only in the integration suite because
// `make test-integration` runs ./test/integration/, ./internal/persistence/
// postgres/ and ./internal/cli/ — not ./internal/memory/, where the end-to-end
// eviction tests live.
func TestDeleteProjectData_EvictsCacheBeforeAnyDelete(t *testing.T) {
	db, mock, cleanup := newMockDBTX(t)
	defer cleanup()

	called := false
	evict := func(ctx context.Context, tx persistence.DBTX, projectID string) (int, error) {
		called = true
		_, err := tx.ExecContext(ctx, "DELETE FROM embedding_cache WHERE content_hash = $1", projectID)
		return 7, err
	}
	repo := NewProjectDataCleanupRepository(db, evict)

	expectStepTexts(mock)
	mock.ExpectBegin()
	expectNoRestriction(mock)
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM embedding_cache")).
		WithArgs("p1").
		WillReturnResult(sqlmock.NewResult(0, 7))
	expectWipeStatements(mock)
	mock.ExpectCommit()

	stats, err := repo.DeleteProjectData(context.Background(), "p1", time.Time{})
	if err != nil {
		t.Fatalf("DeleteProjectData: %v", err)
	}
	if !called {
		t.Fatal("the cache evictor was never invoked")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("eviction did not run first, inside the transaction: %v", err)
	}
	if !stats.CacheEvictionRan {
		t.Error("stats do not record that the eviction ran")
	}
	if stats.CachedEmbeddingsEvicted != 7 {
		t.Errorf("CachedEmbeddingsEvicted = %d, want 7", stats.CachedEmbeddingsEvicted)
	}
}

// A deployment with no evictor wired must SAY so rather than report a zero.
// A count that could mean "nothing to evict" or "never attempted" is the shape
// of control this codebase treats as a defect.
func TestDeleteProjectData_NoEvictorReportsNotAttempted(t *testing.T) {
	db, mock, cleanup := newMockDBTX(t)
	defer cleanup()
	repo := NewProjectDataCleanupRepositoryWithoutCacheEviction(db)

	expectStepTexts(mock)
	mock.ExpectBegin()
	expectNoRestriction(mock)
	expectWipeStatements(mock)
	mock.ExpectCommit()

	stats, err := repo.DeleteProjectData(context.Background(), "p1", time.Time{})
	if err != nil {
		t.Fatalf("DeleteProjectData: %v", err)
	}
	if stats.CacheEvictionRan {
		t.Error("CacheEvictionRan is true with no evictor wired")
	}
	if stats.CachedEmbeddingsEvicted != 0 {
		t.Errorf("CachedEmbeddingsEvicted = %d, want 0", stats.CachedEmbeddingsEvicted)
	}
}

// A bare nil evictor is a WIRING MISTAKE, not a configuration. The wipe it
// produces deletes a project's chunks and keeps every vector derived from them,
// and the only signal is a false in an audit row somebody has to read later.
//
// Raised by the 2026-09-07 companion review: reporting the omission honestly is
// necessary and not sufficient, because it makes the gap visible only after a
// deletion has already happened. Constructing the deleter without an evictor is
// now something a caller has to SAY, so a reviewer sees it in the diff.
func TestNewProjectDataCleanupRepository_RefusesANilEvictor(t *testing.T) {
	db, _, cleanup := newMockDBTX(t)
	defer cleanup()

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("a nil evictor was accepted silently")
		}
		// The message must name the alternative, or the next person's fix is to
		// delete the check.
		if msg, _ := r.(string); !strings.Contains(msg, "NewProjectDataCleanupRepositoryWithoutCacheEviction") {
			t.Errorf("panic message does not name the explicit constructor: %v", r)
		}
	}()
	_ = NewProjectDataCleanupRepository(db, nil)
}

// The deliberate case still exists — some callers genuinely do not evict (the
// transaction-shape tests below), and forcing them through a named constructor
// is the whole point.
func TestNewProjectDataCleanupRepositoryWithoutCacheEviction_IsAllowed(t *testing.T) {
	db, _, cleanup := newMockDBTX(t)
	defer cleanup()
	if repo := NewProjectDataCleanupRepositoryWithoutCacheEviction(db); repo == nil {
		t.Fatal("explicit no-eviction constructor returned nil")
	}
}
