package persistence

// GitHub #477 (design §4.25.2 item 1, review 691f F3): every statement the
// free-text backstop builds for a transcript table carries that table's
// restriction predicate, keyed on the row's own alias, and the predicate
// qualifies a bare id to its table rather than to data_subject_restrictions.
// Scoped to the backstop: the other readers of these tables do not withhold a
// restricted row, as §4.16.1 decided (GitHub #989 owns that question).

import (
	"strings"
	"testing"
)

func TestTextTables477_EveryBackstopStatementCarriesItsRowsPredicate(t *testing.T) {
	for table, alias := range map[string]string{TextTableChatAuditLog: "a.id", TextTableTaskMessages: "m.id"} {
		q := subjectTextSearchFor(table)
		want := LinkedRowNotRestrictedSQL(table, alias)
		if !strings.Contains(q, want) {
			t.Errorf("%s: the statement lacks its restriction predicate:\n%s", table, q)
		}
		if !strings.Contains(want, "dsl.table_name = '"+table+"' AND dsl.row_id = "+alias) {
			t.Errorf("%s: the predicate does not key on the row: %s", table, want)
		}
		if strings.Count(q, "h.table_name = '"+table+"'") != 1 || strings.Count(q, "o.table_name = '"+table+"'") != 1 {
			t.Errorf("%s: the link columns do not read the row's own table:\n%s", table, q)
		}
	}
}

func TestTextTables477_ABareIDIsQualifiedToItsTable(t *testing.T) {
	if got := LinkedRowNotRestrictedSQL(TextTableTaskMessages, "id"); !strings.Contains(got, "dsl.row_id = task_messages.id") {
		t.Errorf("a bare id must be qualified to the table: %s", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("a table without a linked-row rule must panic, never build a predicate")
		}
	}()
	_ = LinkedRowNotRestrictedSQL("users", "u.id")
}

func TestTextTables477_AnUnsearchedTableHasNoStatement(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a table outside the backstop must not get the chunk statement")
		}
	}()
	_ = subjectTextSearchFor("users")
}
