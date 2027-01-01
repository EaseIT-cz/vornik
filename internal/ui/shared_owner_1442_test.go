package ui

// GitHub #1442: every signed-in person had the one name "local:dev" in the
// inbox, the memory page and the task ratings, and "session:admin" in every
// record of the admin pages. Design: 18-security-and-tenancy.md, #1442.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/persistence"
)

// as1442 is the request as the sign-in middleware leaves it.
func as1442(t *testing.T, uid string, form url.Values) *http.Request {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/ui/x", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(&http.Cookie{Name: "vornik_session", Value: "c"})
	req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("c"))
	var out *http.Request
	api.AuthMiddleware(api.AuthConfig{Enabled: true, SessionBackend: keysSessionBackend{role: "admin", uid: uid, projects: []string{"*"}}})(
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { out = r })).ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, out)
	return out.WithContext(admin.ContextWithAdmin(out.Context(), "session:admin"))
}

func TestPerson1442_RecordsNameThePerson(t *testing.T) {
	writes := newUIFakeWebWriteRepo()
	writes.put(pendingWebWriteFixture())
	evictor := &stubMemoryEvictor{}
	srv := NewServer(WithWebWriteRepo(writes), WithMemoryEvictor(evictor))

	srv.WebWriteApprove(httptest.NewRecorder(), as1442(t, "ada", nil), "ww_test_1")
	require.Equal(t, "console:ada", writes.rows["ww_test_1"].Approver)

	srv.MemoryEvictAction(httptest.NewRecorder(), as1442(t, "ada", url.Values{"chunks": {"c1"}, "reason": {"asked"}, "confirm": {"yes"}}), "p1")
	require.Equal(t, "ui:console:ada", evictor.lastBy)

	require.Equal(t, "console:ada", adminPrincipal(as1442(t, "ada", nil)))
	actor := uiAssistActor(as1442(t, "ada", nil))
	require.Equal(t, []string{"human", "ada"}, []string{actor.Kind, actor.AccountID})
}

func TestPerson1442_ARatingUnderTheSharedNameStaysReachable(t *testing.T) {
	const task = "task_rate_1442"
	ratings := newStubUIRatingRepo()
	ratings.rows["exec_1|local:dev"] = &persistence.ExecutionRating{ExecutionID: "exec_1", RaterID: "local:dev", Verdict: persistence.VerdictDown, Reason: "thin"}
	srv := NewServer(WithTaskRepository(ratingTaskRepo(task)), WithExecutionRepository(ratingExecRepo(task)), WithUIExecutionRatingRepository(ratings))
	exec := &persistence.Execution{ID: "exec_1"}
	verdict := func(uid string) string {
		r := as1442(t, uid, nil)
		return srv.loadTaskRating(r.Context(), r, exec).Verdict
	}
	rate := func(uid string, form url.Values) {
		rec := httptest.NewRecorder()
		srv.TaskRate(rec, as1442(t, uid, form), task)
		require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	}
	down, up := string(persistence.VerdictDown), string(persistence.VerdictUp)
	require.Equal(t, down, verdict("ada"))

	rate("ada", url.Values{"verdict": {up}})
	require.Equal(t, up, verdict("ada"))
	require.NotContains(t, ratings.rows, "exec_1|local:dev", "their change replaces it, so the run is not rated twice")
	require.Empty(t, verdict("bob"), "one person's rating is not another's")

	rate("bob", url.Values{"verdict": {down}})
	require.Equal(t, up, verdict("ada"))
	rate("ada", url.Values{"clear": {"1"}})
	require.Empty(t, verdict("ada"))
	require.Equal(t, down, verdict("bob"))
}

// Withdrawing before ever rating again takes the old one away.
func TestPerson1442_ASharedRatingCanBeWithdrawn(t *testing.T) {
	const task = "task_rate_1442"
	ratings := newStubUIRatingRepo()
	ratings.rows["exec_1|local:dev"] = &persistence.ExecutionRating{ExecutionID: "exec_1", RaterID: "local:dev", Verdict: persistence.VerdictDown}
	srv := NewServer(WithTaskRepository(ratingTaskRepo(task)), WithExecutionRepository(ratingExecRepo(task)), WithUIExecutionRatingRepository(ratings))
	srv.TaskRate(httptest.NewRecorder(), as1442(t, "ada", url.Values{"clear": {"1"}}), task)
	require.Empty(t, ratings.rows)
}
