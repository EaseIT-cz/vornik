package postgres

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// GitHub #1175 C4-F7 (found at review, the 2026.12.5 audit): the doctor's list
// of abandoned pushes ran the same scan twice, once for the total and once for
// the rows. sqlmock refuses any statement beyond the one expected. The rows
// and the total on a real database are repotest's pushAbandonedListed.
func TestAbandonedPushes_OneStatement_1175(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mock.ExpectQuery("pushed_state LIKE 'abandoned:%'").WithArgs(20).WillReturnRows(
		sqlmock.NewRows([]string{"task_id", "action_id", "pushed_state", "url", "count"}).
			AddRow("t1", "", "abandoned:COMPLETED", "https://hooks.example/a", 7).
			AddRow("t2", "a2", "abandoned:executed", "https://hooks.example/b", 7))
	rows, total, err := NewCompanionPushOutbox(db).AbandonedPushes(context.Background(), 20)
	if err != nil || total != 7 || len(rows) != 2 || rows[1].ActionID != "a2" {
		t.Fatalf("rows %+v total %d err %v", rows, total, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
