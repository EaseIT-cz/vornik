package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #990 (GDPR design §4.28.2 item 3). Found at review (the design),
// observable at integration (these handlers): the operator's profile pages
// showed a profile under an Art 18 restriction with nothing to say so; the
// dispatcher now leaves it out, and the operator must see why.
func TestOperators990_ARestrictedProfileIsMarked(t *testing.T) {
	repo := newStubOperatorProfileRepo()
	repo.rows["op-r"] = &persistence.OperatorProfile{OperatorID: "op-r", Notes: "restricted notes"}
	repo.rows["op-p"] = &persistence.OperatorProfile{OperatorID: "op-p", Notes: "plain notes"}
	db := sqlitetest.Memory(t)
	sqlitetest.RestrictRow(t, db.DB, "operator_profile", "op-r", "p")
	s := newOperatorAPIServer(repo)
	s.SetRestrictionMarks(persistence.NewSQLRestrictionScreen(db.DB))

	show := func(id string) string {
		rec := httptest.NewRecorder()
		s.ShowOperator(rec, withAdminKey(httptest.NewRequest(http.MethodGet, "/api/v1/operators/"+id, nil)), id)
		if rec.Code != http.StatusOK {
			t.Fatalf("show %s: %d %s", id, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	if got := show("op-r"); !strings.Contains(got, `"restricted":true`) || !strings.Contains(got, "restricted notes") {
		t.Fatalf("a restricted profile is shown, marked: %s", got)
	}
	if got := show("op-p"); strings.Contains(got, `"restricted"`) {
		t.Fatalf("an unrestricted profile carries no mark: %s", got)
	}

	// The list marks too (review a5f4 F2).
	rec := httptest.NewRecorder()
	s.ListOperators(rec, withAdminKey(httptest.NewRequest(http.MethodGet, "/api/v1/operators", nil)))
	if n := strings.Count(rec.Body.String(), `"restricted":true`); rec.Code != http.StatusOK || n != 1 {
		t.Fatalf("list: %d, %d marks: %s", rec.Code, n, rec.Body.String())
	}
}
