package ui

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #990 (GDPR design §4.28.2 item 3). Found at review, observable at
// integration (these pages): a profile under an Art 18 restriction is left
// out of the dispatcher's prompt; the console's profile pages show it
// marked, so the operator sees why. Marks from the real screen over SQLite.
func TestMemoryOperators990_ARestrictedProfileIsMarked(t *testing.T) {
	db := sqlitetest.Memory(t)
	sqlitetest.RestrictRow(t, db.DB, "operator_profile", "telegram:42", "p")
	now := time.Now().UTC()
	src := &stubOperatorProfiles{
		rows: []*persistence.OperatorProfile{
			{OperatorID: "telegram:42", Notes: "restricted notes", UpdatedAt: now},
			{OperatorID: "webchat:abc", Notes: "plain notes", UpdatedAt: now},
		},
		getRow: &persistence.OperatorProfile{OperatorID: "telegram:42", Notes: "restricted notes", UpdatedAt: now, CreatedAt: now},
	}
	s := NewServer(WithLogger(quietLogger()), WithOperatorProfileSource(src), WithRestrictionMarks(persistence.NewSQLRestrictionScreen(db.DB)))

	rec := httptest.NewRecorder()
	s.MemoryOperators(rec, withAdminUI(httptest.NewRequest("GET", "/ui/memory/operators", nil)))
	if n := strings.Count(rec.Body.String(), ">restricted (Art 18)<"); n != 1 {
		t.Fatalf("list: %d marks, want 1", n)
	}
	rec = httptest.NewRecorder()
	s.MemoryOperator(rec, withAdminUI(httptest.NewRequest("GET", "/ui/memory/operators/telegram:42", nil)), "telegram:42")
	if body := rec.Body.String(); !strings.Contains(body, ">restricted (Art 18)<") || !strings.Contains(body, "restricted notes") {
		t.Fatal("detail: the restricted profile is shown, marked")
	}
}
