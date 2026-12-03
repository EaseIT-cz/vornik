package persistence

import (
	"context"
	"testing"
)

// GitHub #989, review ca91 F4: the table name is interpolated into SQL, so
// any table outside the three transcript tables panics before a query is
// built.
func TestRestrictedLinkedRows989_RefusesATableOutsideTheRule(t *testing.T) {
	for _, table := range []string{"tasks", "chat_audit_log' OR '1'='1", ""} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("table %q was accepted", table)
				}
			}()
			_, _ = NewSQLRestrictionScreen(nil).RestrictedLinkedRows(context.Background(), table, []string{"x"})
		}()
	}
}
