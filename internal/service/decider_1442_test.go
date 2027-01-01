package service

// GitHub #1442 (found at review, observed at production): every signed-in
// person was recorded under one name, "local:dev" or "session:admin", as the
// approver of a change; the REST approver was whatever the request body said, so
// an administrator approved their own proposal under a second name; and a
// config_apply of a project's repair chat asked nobody about the whole
// installation. Design: 18-security-and-tenancy.md, Amendment 2026-12-26 (#1442).
//
// The proof drives the production parts: api.AuthMiddleware, the REST routes,
// the console's handler, the wizard and the SQLite stores.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/projectwizard"
	"vornik.io/vornik/internal/ui"
)

type applier1442 struct{ actors []string }

func (a *applier1442) Apply(_ context.Context, _, actor string, _ bool) error {
	a.actors = append(a.actors, actor)
	return nil
}
func (*applier1442) Rollback(context.Context, string) error { return nil }

// storedKey1442 is one key in the database. REST names it by its id, the admin
// gate by its hash.
type storedKey1442 struct{ raw string }

func (k storedKey1442) LookupActiveByHash(_ context.Context, hash string) (*persistence.APIKey, error) {
	if hash != apikey.Hash(k.raw) {
		return nil, persistence.ErrNotFound
	}
	return &persistence.APIKey{ID: "k1", KeyHash: hash, ProjectID: "proj-a"}, nil
}

type world1442 struct {
	rest, console http.Handler
	proposals     persistence.ProposalRepository
	drafts        *sqlite.ProjectWizardSessionRepository
	applier       *applier1442
	storedKey     string
}

func newWorld1442(t *testing.T, authEnabled bool) *world1442 {
	t.Helper()
	db := sqlitetest.Memory(t)
	w := &world1442{applier: &applier1442{}, proposals: sqlite.NewProposalRepository(db.DB), drafts: sqlite.NewProjectWizardSessionRepository(db.DB)}
	raw, err := apikey.Generate("proj-a")
	require.NoError(t, err)
	w.storedKey = raw
	adminCfg := config.AdminConfig{Enabled: true, AllowedKeys: []string{"admin-key", raw}}
	wizard := &projectwizard.Wizard{Sessions: w.drafts, Validator: projectwizard.RegistryValidator{}, Chat: &fakeWizardChatProvider{content: `{"message":"Which sites?"}`}}
	signIn := api.AuthMiddleware(api.AuthConfig{Enabled: authEnabled, StaticAPIKeys: map[string][]string{"admin-key": nil}, APIKeyLookup: storedKey1442{raw}, SessionBackend: sessions1440{
		"ada": {auth.RoleAdmin, []string{"*"}},
		"bob": {auth.RoleAdmin, []string{"*"}},
	}})
	rest := api.NewServer(api.WithProposalStore(w.proposals), api.WithProposalApplier(w.applier), api.WithProjectWizard(newProjectWizardAdapter(wizard)),
		api.WithAdminClassKeys(adminCfg))
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/operator/proposals", rest.OperatorProposals)
	mux.HandleFunc("/api/v1/operator/proposals/", rest.OperatorProposalItem)
	mux.HandleFunc("/api/v1/projects/wizard/converse", rest.ProjectWizardConverse)
	mux.HandleFunc("/api/v1/projects/wizard/draft/cancel", rest.ProjectWizardCancel)
	w.rest = signIn(mux)
	console := ui.NewServer(ui.WithProposalStore(w.proposals), ui.WithOperatorCapability(adminCfg),
		ui.WithWizardSessionLister(w.drafts), ui.WithWizardEnabled(true))
	w.console = signIn(wrapUIAdminGate(zerolog.Nop(), adminCfg, console.Handler()))
	return w
}

func (w *world1442) call(t *testing.T, h http.Handler, who, method, path, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	switch who {
	case "":
	case "stored-key":
		req.Header.Set("Authorization", "Bearer "+w.storedKey)
	case "admin-key":
		req.Header.Set("Authorization", "Bearer "+who)
	default:
		req.AddCookie(&http.Cookie{Name: "vornik_session", Value: who})
		req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken(who))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func (w *world1442) post(t *testing.T, who, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return w.call(t, w.rest, who, http.MethodPost, path, "application/json", body)
}

func (w *world1442) propose(t *testing.T, who, as string) string {
	t.Helper()
	rec := w.post(t, who, "/api/v1/operator/proposals", `{"kind":"config","blastRadius":"daemon","title":"t","proposedBy":"`+as+`"}`)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var p struct{ ID string }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &p))
	return p.ID
}

func (w *world1442) approver(t *testing.T, id string) string {
	t.Helper()
	p, err := w.proposals.GetByID(context.Background(), id)
	require.NoError(t, err)
	return p.Approver
}

func TestDecider1442_TheApproverIsWhoSignedIn(t *testing.T) {
	w := newWorld1442(t, true)
	key := "api_key_sha256:" + config.KeyHashID("admin-key")
	for _, tc := range []struct{ who, want string }{{"bob", "console:bob"}, {"admin-key", key}, {"stored-key", "api_key_id:k1"}} {
		id := w.propose(t, "ada", "ada")
		rec := w.post(t, tc.who, "/api/v1/operator/proposals/"+id+"/decide", `{"decision":"approve","actor":"somebody else"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, tc.want, w.approver(t, id))
		rec = w.post(t, tc.who, "/api/v1/operator/proposals/"+id+"/apply", `{"actor":"somebody else"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, tc.want, w.applier.actors[len(w.applier.actors)-1])
	}
}

func TestDecider1442_TheConsoleNamesTheAdministrator(t *testing.T) {
	w := newWorld1442(t, true)
	id := w.propose(t, "ada", "ada")
	rec := w.call(t, w.console, "bob", http.MethodPost, "/ui/admin/control-plane", "application/x-www-form-urlencoded",
		url.Values{"id": {id}, "action": {"approve"}}.Encode())
	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.Equal(t, "console:bob", w.approver(t, id))
}

func TestDecider1442_NobodyApprovesTheirOwnProposalUnderASecondName(t *testing.T) {
	for _, who := range []string{"ada", "admin-key", "stored-key"} {
		w := newWorld1442(t, true)
		id := w.propose(t, who, "agent-x")
		rec := w.post(t, who, "/api/v1/operator/proposals/"+id+"/decide", `{"decision":"approve","actor":"somebody else"}`)
		require.Equal(t, http.StatusConflict, rec.Code, "%s approved their own proposal: %s", who, rec.Body.String())
		page := w.call(t, w.console, who, http.MethodPost, "/ui/admin/control-plane", "application/x-www-form-urlencoded",
			url.Values{"id": {id}, "action": {"approve"}}.Encode())
		require.Contains(t, page.Header().Get("Location"), "done=self-approval", who)
		require.Empty(t, w.approver(t, id))
		// They may still withdraw it.
		rec = w.post(t, who, "/api/v1/operator/proposals/"+id+"/decide", `{"decision":"reject"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
}

// One person, no sign-in: the proposer is what the caller says, or nothing
// could ever be approved.
func TestDecider1442_WithoutSignInTheOnePersonStillDecides(t *testing.T) {
	w := newWorld1442(t, false)
	id := w.propose(t, "", "agent-x")
	rec := w.post(t, "", "/api/v1/operator/proposals/"+id+"/decide", `{"decision":"approve","actor":"agent-x"}`)
	require.Equal(t, http.StatusConflict, rec.Code, "an approval that names the proposer")
	rec = w.post(t, "", "/api/v1/operator/proposals/"+id+"/decide", `{"decision":"approve","actor":"vera"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "local:dev", w.approver(t, id))
}

// A draft started before this change is under the shared name: every signed-in
// person continues it, as before. A new one is its author's alone.
func TestDecider1442_OldDraftsStayReachable(t *testing.T) {
	w := newWorld1442(t, true)
	ctx := context.Background()
	turn := []byte(`[{"role":"user","content":"track the news"},{"role":"assistant","content":"Which sites?"}]`)
	for id, owner := range map[string]string{"old": "local:dev", "adas": "console:ada"} {
		require.NoError(t, w.drafts.Insert(ctx, &persistence.ProjectWizardSession{ID: id, OperatorID: owner, Transcript: turn, UpdatedAt: time.Now().UTC()}))
	}
	sees := func(who, path string) string {
		rec := w.call(t, w.console, who, http.MethodGet, path, "", "")
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	require.Contains(t, sees("ada", "/ui/projects"), "2 unfinished wizard drafts")
	require.Contains(t, sees("bob", "/ui/projects"), "1 unfinished wizard draft")
	require.Contains(t, sees("bob", "/ui/projects/new/wizard?session=old"), "track the news")
	require.NotContains(t, sees("bob", "/ui/projects/new/wizard?session=adas"), "track the news")

	turnBy := func(who, id string) int {
		return w.post(t, who, "/api/v1/projects/wizard/converse", `{"session_id":"`+id+`","message":"the daily ones"}`).Code
	}
	require.Equal(t, http.StatusOK, turnBy("bob", "old"))
	require.Equal(t, http.StatusNotFound, turnBy("bob", "adas"))
	require.Equal(t, http.StatusOK, turnBy("bob", ""))
	mine, err := w.drafts.ListByOperator(ctx, "console:bob", 10)
	require.NoError(t, err)
	require.Len(t, mine, 1, "a new draft belongs to the person")
}

// GitHub #1495, found at review: a proposal filed before 2027.1.0 without a name
// is under "operator". Whoever filed it could approve it, because no name
// matches. Now nobody approves it; they file it again.
func TestDecider1495_NobodyApprovesAProposalThatDoesNotSayWhoFiledIt(t *testing.T) {
	old := func(w *world1442) string {
		p := &persistence.ControlPlaneProposal{ID: "cpp_old", Kind: "config", BlastRadius: "daemon", Title: "t", Status: persistence.ProposalStatusDraft, ProposedBy: "operator"}
		require.NoError(t, w.proposals.Create(context.Background(), p))
		return p.ID
	}
	for _, who := range []string{"ada", "admin-key", "stored-key"} {
		w := newWorld1442(t, true)
		id := old(w)
		rec := w.post(t, who, "/api/v1/operator/proposals/"+id+"/decide", `{"decision":"approve"}`)
		require.Equal(t, http.StatusConflict, rec.Code, "%s: %s", who, rec.Body.String())
		require.Contains(t, rec.Body.String(), "PROPOSER_UNKNOWN")
		page := w.call(t, w.console, who, http.MethodPost, "/ui/admin/control-plane", "application/x-www-form-urlencoded",
			url.Values{"id": {id}, "action": {"approve"}}.Encode())
		require.Contains(t, page.Header().Get("Location"), "done=proposer-unknown", who)
		require.Empty(t, w.approver(t, id))
		rec = w.post(t, who, "/api/v1/operator/proposals/"+id+"/decide", `{"decision":"reject"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}
	// Without sign-in there is one person, and "operator" is a new row's name too.
	w := newWorld1442(t, false)
	rec := w.post(t, "", "/api/v1/operator/proposals/"+old(w)+"/decide", `{"decision":"approve"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}
