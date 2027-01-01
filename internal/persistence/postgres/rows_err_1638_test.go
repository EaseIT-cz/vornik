package postgres

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// GitHub #1638 (found at review): GetEpoch must surface rows.Err() instead of
// reporting sql.ErrNoRows when the read fails mid-iteration. RowError(0)
// makes the first Next() return false with a non-nil rows.Err().
func TestCorpusEpochRepository_GetEpoch_RowsErrSurfaces_1638(t *testing.T) {
	db, mock, cleanup := newMockDBTX(t)
	defer cleanup()
	repo := NewCorpusEpochRepository(db)
	boom := errors.New("mid-iteration read failure")
	mock.ExpectQuery(regexp.QuoteMeta("FROM corpus_epochs")).
		WithArgs("e1").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow("e1").RowError(0, boom))
	_, err := repo.GetEpoch(context.Background(), "e1")
	if !errors.Is(err, boom) {
		t.Fatalf("GetEpoch err = %v, want the rows.Err() %v", err, boom)
	}
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetEpoch returned sql.ErrNoRows for a read failure")
	}
}
