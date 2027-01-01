package repotest

import (
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence/subjectstore"
)

// SchemaColumn is one column of a migrated database.
type SchemaColumn struct{ Table, Name, Type string }

// CheckSchemaDecided fails for each table and column of the schema that nobody
// decided for an erasure (GitHub #1430: 91 of 182 tables were in no list, and two
// of them held chat ids that nothing ever deleted).
//
// see LLD § https://docs.vornik.io §15.24
func CheckSchemaDecided(t *testing.T, columns []SchemaColumn) {
	t.Helper()
	tables, unmasked, matched := map[string]bool{}, 0, 0
	for _, c := range columns {
		if !tables[c.Table] {
			tables[c.Table] = true
			checkTableDecided(t, c.Table)
		}
		masked := subjectstore.MaskedColumns(c.Table)
		if slices.Contains(masked, c.Name) || strings.HasSuffix(c.Name, "_at") {
			continue
		}
		matches := datasubject.PersonColumn.MatchString(c.Name) && !strings.HasSuffix(c.Name, "_hash") && !strings.HasSuffix(c.Name, "_sha256")
		textLeft := len(masked) > 0 && holdsText(c.Type)
		if !matches && !textLeft {
			continue
		}
		if matches {
			matched++
		} else {
			unmasked++
		}
		if !slices.Contains(strings.Fields(datasubject.ReadColumns[c.Table]), c.Name) {
			t.Errorf("%s.%s is not decided: read what is stored in it, then see datasubject.ReadColumns", c.Table, c.Name)
		}
	}
	if len(tables) < 100 || matched < 200 || unmasked < 50 {
		t.Fatalf("examined only %d tables, %d person columns, %d columns beside masked ones: the listing is broken", len(tables), matched, unmasked)
	}
	t.Logf("examined %d tables and %d columns; %d can mean a person by their name, %d more are left beside masked ones",
		len(tables), len(columns), matched, unmasked)
}

func checkTableDecided(t *testing.T, table string) {
	t.Helper()
	got := datasubject.TableTreatments(table)
	none := slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, datasubject.NoPersonalDataMark) })
	switch {
	case len(got) == 0:
		t.Errorf("table %s is in no list: decide what an erasure does with it (datasubject/schema_coverage.go)", table)
	case none && len(got) > 1:
		t.Errorf("table %s is said to hold no personal data and is also in another list: %q", table, got)
	case len(subjectstore.MaskedColumns(table)) > 0 && !slices.Contains(got, "deleted or masked"):
		t.Errorf("table %s is masked, but no report says so (datasubject.personRowKinds)", table)
	}
}

// holdsText is true for a text or JSON type of either database.
func holdsText(typ string) bool {
	typ = strings.ToLower(typ)
	return strings.Contains(typ, "text") || strings.Contains(typ, "json") || strings.Contains(typ, "char") || typ == "blob"
}

// CheckDecidedTablesExist fails for a list entry that names no table or column
// of either database: a stale entry hides that nothing was decided.
func CheckDecidedTablesExist(t *testing.T, columns []SchemaColumn) {
	t.Helper()
	have := map[string]bool{}
	for _, c := range columns {
		have[c.Table], have[c.Table+"."+c.Name] = true, true
	}
	for _, table := range datasubject.DecidedTables() {
		if !have[table] {
			t.Errorf("table %s is decided, but no database has it", table)
		}
	}
	for table, cols := range datasubject.ReadColumns {
		for _, c := range strings.Fields(cols) {
			if !have[table+"."+c] {
				t.Errorf("column %s.%s is listed, but no database has it", table, c)
			}
			if slices.Contains(subjectstore.MaskedColumns(table), c) {
				t.Errorf("column %s.%s is masked and also listed as left", table, c)
			}
		}
	}
	for table := range have {
		for _, c := range subjectstore.MaskedColumns(table) {
			if !have[table+"."+c] {
				t.Errorf("column %s.%s is masked, but no database has it", table, c)
			}
		}
	}
}
