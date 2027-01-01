package sqlite_test

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence/repotest"
)

func TestSchemaDecidedForErasure_1430(t *testing.T) {
	rows, err := newTestDB(t).QueryContext(context.Background(), `SELECT m.name, c.name, c.type
		FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var columns []repotest.SchemaColumn
	for rows.Next() {
		var c repotest.SchemaColumn
		if err := rows.Scan(&c.Table, &c.Name, &c.Type); err != nil {
			t.Fatal(err)
		}
		columns = append(columns, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	repotest.CheckSchemaDecided(t, columns)
}
