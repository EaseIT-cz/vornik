package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// GitHub #1638 (found at review): GetEpoch must surface rows.Err() instead of
// reporting sql.ErrNoRows when the read fails mid-iteration.
func TestCorpusEpochRepository_GetEpoch_RowsErrSurfaces_1638(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	repo := NewCorpusEpochRepository(db)
	boom := errors.New("mid-iteration read failure")
	mock.ExpectQuery("FROM corpus_epochs").WithArgs("e1").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("x").RowError(0, boom))
	_, err = repo.GetEpoch(context.Background(), "e1")
	if !errors.Is(err, boom) {
		t.Fatalf("GetEpoch err = %v, want the rows.Err() %v", err, boom)
	}
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetEpoch returned sql.ErrNoRows for a read failure")
	}
}

// GitHub #1638: ClaimBatch must check rows.Err() after the candidate loop.
// RowError(0) fails the first Next() with no candidates collected, so the
// error must surface instead of an empty (successful) batch.
func TestIngestQueueRepository_ClaimBatch_RowsErrSurfaces_1638(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	repo := NewIngestQueueRepository(db)
	boom := errors.New("mid-iteration read failure")
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT id FROM project_ingest_queue").
		WithArgs("p1", sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("x").RowError(0, boom))
	mock.ExpectRollback()
	_, err = repo.ClaimBatch(context.Background(), "p1", 5)
	if !errors.Is(err, boom) {
		t.Fatalf("ClaimBatch err = %v, want the rows.Err() %v", err, boom)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet sql expectations: %v", err)
	}
}
