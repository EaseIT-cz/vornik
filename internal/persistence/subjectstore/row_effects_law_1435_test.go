package subjectstore_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// GitHub #1435 (found at review, 2026-12-26): DeleteRow took an extracted
// document for a plain row and left its folder. Every linkable table says what
// hangs on it. A table with a path in it is refused, and a table that a foreign
// key names lists that child. It reads the SQLite schema and the cascade graph
// of both drivers; a pointer without a foreign key is seen only by a reader.
func TestLaw1435_EveryLinkableTableSaysWhatHangsOnIt(t *testing.T) {
	db := sqlitetest.Memory(t)
	effects := subjectstore.RowEffects()
	tables := datasubject.LinkableTables()
	if len(effects) != len(tables) {
		t.Errorf("%d tables described, %d linkable", len(effects), len(tables))
	}
	pathColumn := regexp.MustCompile(`(^|_)(path|file|folder|dir|key_prefix)$`)
	store := subjectstore.New(nil, sqlite.SubjectStoreDialect())
	withColumns := 0
	for _, table := range tables {
		e, ok := effects[table]
		if !ok || e.Why == "" {
			t.Errorf("%s: say in deleteRowEffects what hangs on a row", table)
			continue
		}
		err := store.DeleteRow(context.Background(), datasubject.LinkableTable(table), "x")
		if err == nil || strings.Contains(err.Error(), "refusing to delete") != e.Refused {
			t.Errorf("%s: described as refused=%v, DeleteRow says %v", table, e.Refused, err)
		}
		for _, edge := range persistence.SQLiteCascadeGraph {
			if edge.Parent == table && !e.Refused && !strings.Contains(e.Why, edge.Child) &&
				(edge.Child != "project_memory_quarantine" || !strings.Contains(e.Why, "quarantined copies")) {
				t.Errorf("%s: %s.%s hangs on it and is not named", table, edge.Child, edge.Column)
			}
		}
		rows, err := db.Query(`SELECT name FROM pragma_table_info($1)`, table)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for rows.Next() {
			var col string
			if err := rows.Scan(&col); err != nil {
				t.Fatal(err)
			}
			seen++
			if pathColumn.MatchString(col) && !e.Refused {
				t.Errorf("%s.%s names a file: DeleteRow must refuse the table", table, col)
			}
		}
		_ = rows.Close()
		if seen > 0 {
			withColumns++
		}
	}
	t.Logf("examined %d linkable tables, %d of them in the SQLite schema", len(tables), withColumns)
}
