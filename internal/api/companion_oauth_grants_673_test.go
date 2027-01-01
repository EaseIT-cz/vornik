package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #673 slice 4b1 (LLD 25 F2.8): the OAuth grants of a project's
// companion keys are listed and revoked per client, by the project's
// operator or by the key holder for their own key.

type grantsEnv673 struct {
	t      *testing.T
	s      *Server
	repo   *sqlite.CompanionOAuthRepository
	keys   *sqlite.APIKeyRepository
	cfg    *config.Config
	audits *grantsAudit673
}

type grantsAudit673 struct {
	persistence.AdminAuditRepository
	rows []*persistence.AdminAuditEntry
}

func (a *grantsAudit673) Insert(_ context.Context, e *persistence.AdminAuditEntry) error {
	a.rows = append(a.rows, e)
	return nil
}

func newGrantsEnv673(t *testing.T) *grantsEnv673 {
	t.Helper()
	db := sqlitetest.File(t, "grants673.db")
	e := &grantsEnv673{t: t, repo: sqlite.NewCompanionOAuthRepository(db.DB), keys: sqlite.NewAPIKeyRepository(db.DB), audits: &grantsAudit673{}}
	e.cfg = &config.Config{}
	e.cfg.Companion.OAuth = config.CompanionOAuthConfig{Enabled: true, PublicURL: base673}
	e.s = NewServer(WithConfig(e.cfg), WithCompanionOAuth(e.repo), WithAPIKeyRepository(e.keys), WithAdminAuditRepository(e.audits))
	return e
}

// key stores a companion key and returns it.
func (e *grantsEnv673) key(project, prefix string) *persistence.APIKey {
	e.t.Helper()
	k := &persistence.APIKey{ID: persistence.GenerateID("akey"), ProjectID: project, Name: "k-" + prefix, KeyHash: persistence.GenerateID("h"),
		KeyPrefix: prefix, ClientKind: "claude-code", SessionLabel: "label-" + prefix, CreatedAt: time.Now()}
	if err := e.keys.Create(context.Background(), k); err != nil {
		e.t.Fatal(err)
	}
	return k
}

// grant gives client a live refresh token for key and returns the client id.
func (e *grantsEnv673) grant(k *persistence.APIKey, name string) string {
	e.t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	id := "oac_" + persistence.GenerateID("c")
	if err := e.repo.CreateOAuthClient(ctx, persistence.OAuthClient{ID: id, Name: name, RedirectURIs: []string{cb673}, CreatedAt: now}); err != nil {
		e.t.Fatal(err)
	}
	if err := e.repo.CreateOAuthToken(ctx, persistence.OAuthToken{ID: persistence.GenerateID("oat"), Kind: persistence.OAuthTokenRefresh,
		TokenHash: auth.HashOAuthToken(persistence.GenerateID("raw")), ClientID: id, KeyID: k.ID, Resource: resource673,
		FamilyID: persistence.GenerateID("fam"), FamilyStartedAt: now, ExpiresAt: now.Add(24 * time.Hour), CreatedAt: now}); err != nil {
		e.t.Fatal(err)
	}
	return id
}

type grantsBody673 struct {
	Grants []struct {
		ClientID   string `json:"client_id"`
		ClientName string `json:"client_name"`
		KeyID      string `json:"key_id"`
		KeyPrefix  string `json:"key_prefix"`
		KeyLabel   string `json:"key_label"`
	} `json:"grants"`
}

// list calls the grants endpoint as caller (nil: an operator with auth off).
func (e *grantsEnv673) list(caller *persistence.APIKey, query string) (*httptest.ResponseRecorder, grantsBody673) {
	e.t.Helper()
	r := withKey(httptest.NewRequest(http.MethodGet, "/api/v1/companion/oauth/grants?"+query, nil), caller)
	w := httptest.NewRecorder()
	e.s.CompanionOAuthGrants(w, r)
	var b grantsBody673
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	return w, b
}

func (e *grantsEnv673) revoke(caller *persistence.APIKey, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/companion/oauth/revoke", strings.NewReader(body))
	if caller == nil {
		r = authDisabledReq(r) // the administrator
	}
	r = withKey(r, caller)
	r.RemoteAddr = "198.51.100.30:5000"
	w := httptest.NewRecorder()
	e.s.CompanionOAuthRevokeClient(w, r)
	return w
}

func clientIDs673(b grantsBody673) map[string]bool {
	out := map[string]bool{}
	for _, g := range b.Grants {
		out[g.ClientID] = true
	}
	return out
}

func TestCompanionOAuthGrants673_ListsAProjectsGrants(t *testing.T) {
	e := newGrantsEnv673(t)
	k1, k2, other := e.key("proj-a", "sk-vornik-aa1"), e.key("proj-a", "sk-vornik-aa2"), e.key("proj-b", "sk-vornik-bb1")
	c1, c2, c3 := e.grant(k1, "Claude"), e.grant(k2, "Claude Desktop"), e.grant(other, "Elsewhere")

	w, b := e.list(nil, "project=proj-a")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	got := clientIDs673(b)
	if !got[c1] || !got[c2] || got[c3] || len(b.Grants) != 2 {
		t.Fatalf("grants %+v; want %s and %s, not another project's %s", b.Grants, c1, c2, c3)
	}
	for _, g := range b.Grants {
		if g.ClientID == c1 && (g.KeyPrefix != "sk-vornik-aa1" || g.KeyLabel != "label-sk-vornik-aa1" || g.ClientName != "Claude") {
			t.Fatalf("row %+v lacks the key's prefix, label or the client's name", g)
		}
	}
	for _, secret := range []string{"token", "hash", "vo_rt_", "vo_at_"} {
		if strings.Contains(strings.ToLower(w.Body.String()), secret) {
			t.Fatalf("the list carries %q: %s", secret, w.Body.String())
		}
	}
	// The key filter, by id and by a unique prefix; the filtered path joins
	// the key's prefix and label too.
	for _, q := range []string{"project=proj-a&key=" + k1.ID, "project=proj-a&key=sk-vornik-aa1"} {
		_, fb := e.list(nil, q)
		if len(fb.Grants) != 1 || fb.Grants[0].ClientID != c1 || fb.Grants[0].KeyPrefix != "sk-vornik-aa1" {
			t.Fatalf("%s: %+v", q, fb.Grants)
		}
	}
	if w, _ := e.list(nil, "project=proj-a&key=sk-vornik-aa"); w.Code != http.StatusBadRequest {
		t.Fatalf("an ambiguous prefix: %d", w.Code)
	}
	if w, _ := e.list(nil, "project=proj-a&key="+other.ID); w.Code != http.StatusNotFound {
		t.Fatalf("another project's key: %d", w.Code)
	}
}

func TestCompanionOAuthGrants673_AKeyHolderSeesAndRevokesOnlyTheirOwn(t *testing.T) {
	e := newGrantsEnv673(t)
	mine, theirs := e.key("proj-a", "sk-vornik-mm1"), e.key("proj-a", "sk-vornik-tt1")
	cMine, cTheirs := e.grant(mine, "Mine"), e.grant(theirs, "Theirs")

	// The key filter is forced to the caller's own key, whatever was sent.
	_, b := e.list(mine, "project=proj-a&key="+theirs.ID)
	if len(b.Grants) != 1 || b.Grants[0].ClientID != cMine {
		t.Fatalf("a key holder listed %+v; want only their own %s", b.Grants, cMine)
	}
	if w := e.revoke(mine, `{"project":"proj-a","key_id":"`+theirs.ID+`","client_id":"`+cTheirs+`"}`); w.Code != http.StatusNotFound {
		t.Fatalf("a key holder revoking another key's client: %d", w.Code)
	}
	if w := e.revoke(mine, `{"project":"proj-a","key_id":"`+mine.ID+`","client_id":"`+cMine+`"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"revoked":true`) {
		t.Fatalf("a key holder revoking their own client: %d %s", w.Code, w.Body.String())
	}
	if _, b := e.list(nil, "project=proj-a"); clientIDs673(b)[cMine] || !clientIDs673(b)[cTheirs] {
		t.Fatalf("after the revoke: %+v; want %s gone and %s kept", b.Grants, cMine, cTheirs)
	}
}

func TestCompanionOAuthGrants673_RevokeOneClientAndAudit(t *testing.T) {
	e := newGrantsEnv673(t)
	k, other := e.key("proj-a", "sk-vornik-rr1"), e.key("proj-b", "sk-vornik-rr2")
	c1, c2 := e.grant(k, "One"), e.grant(k, "Two")
	if w := e.revoke(nil, `{"project":"proj-a","key_id":"`+other.ID+`","client_id":"`+c1+`"}`); w.Code != http.StatusNotFound {
		t.Fatalf("a key of another project: %d", w.Code)
	}
	if w := e.revoke(nil, `{"project":"proj-a","key_id":"`+k.ID+`","client_id":"`+c1+`"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"revoked":true`) {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	_, b := e.list(nil, "project=proj-a")
	if clientIDs673(b)[c1] || !clientIDs673(b)[c2] {
		t.Fatalf("after revoking %s: %+v; the key's other client must stay", c1, b.Grants)
	}
	if len(e.audits.rows) != 1 || e.audits.rows[0].Action != "companion.oauth.revoked" || e.audits.rows[0].IP != "198.51.100.30" ||
		!strings.Contains(e.audits.rows[0].After, "sk-vornik-rr1") || strings.Contains(strings.ToLower(e.audits.rows[0].After), "token") {
		t.Fatalf("audit %+v", e.audits.rows)
	}
	// Nothing live: revoked false, no audit row.
	if w := e.revoke(nil, `{"project":"proj-a","key_id":"`+k.ID+`","client_id":"`+c1+`"}`); !strings.Contains(w.Body.String(), `"revoked":false`) {
		t.Fatalf("a second revoke: %s", w.Body.String())
	}
	if len(e.audits.rows) != 1 {
		t.Fatalf("a revoke that changed nothing wrote an audit row: %d rows", len(e.audits.rows))
	}
}

func TestCompanionOAuthGrants673_OffIs404AndTheGateHolds(t *testing.T) {
	e := newGrantsEnv673(t)
	e.key("proj-a", "sk-vornik-gg1")
	// A key of another project is refused by the project gate.
	foreign := &persistence.APIKey{ID: "akey_foreign", ProjectID: "proj-b", ClientKind: "claude-code"}
	if w, _ := e.list(foreign, "project=proj-a"); w.Code != http.StatusNotFound && w.Code != http.StatusForbidden {
		t.Fatalf("a key of another project listed proj-a: %d", w.Code)
	}
	e.cfg.Companion.OAuth.Enabled = false
	if w, _ := e.list(nil, "project=proj-a"); w.Code != http.StatusNotFound {
		t.Fatalf("list while off: %d", w.Code)
	}
	if w := e.revoke(nil, `{"project":"proj-a","key_id":"x","client_id":"y"}`); w.Code != http.StatusNotFound {
		t.Fatalf("revoke while off: %d", w.Code)
	}
}

func TestCompanionOAuthGrants673_CompanionKeysMayCallBothPaths(t *testing.T) {
	for _, p := range []string{"/api/v1/companion/oauth/grants", "/api/v1/companion/oauth/revoke"} {
		if !isCompanionAllowedPath(p) {
			t.Errorf("%s must be a companion-allowed path", p)
		}
	}
	if isCompanionAllowedPath("/api/v1/companion/oauth/grantsx") {
		t.Error("the allowlist must be exact")
	}
}

// Review 8044 F1: with auth on, an operator's request scoped to another
// project is refused by the project gate on both endpoints.
func TestCompanionOAuthGrants673_TheProjectGateRefusesAnotherProject(t *testing.T) {
	e := newGrantsEnv673(t)
	k := e.key("proj-a", "sk-vornik-pg1")
	c := e.grant(k, "Gated")
	scoped := func(r *http.Request) *http.Request {
		ctx := context.WithValue(r.Context(), authEnabledKey, true)
		return r.WithContext(context.WithValue(ctx, projectIDKey, []string{"proj-b"}))
	}
	w := httptest.NewRecorder()
	e.s.CompanionOAuthGrants(w, scoped(httptest.NewRequest(http.MethodGet, companionOAuthGrantsPath+"?project=proj-a", nil)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("list scoped to proj-b: %d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	body := `{"project":"proj-a","key_id":"` + k.ID + `","client_id":"` + c + `"}`
	e.s.CompanionOAuthRevokeClient(w, scoped(httptest.NewRequest(http.MethodPost, companionOAuthRevokePath, strings.NewReader(body))))
	if w.Code != http.StatusNotFound {
		t.Fatalf("revoke scoped to proj-b: %d %s", w.Code, w.Body.String())
	}
	if _, b := e.list(nil, "project=proj-a"); !clientIDs673(b)[c] {
		t.Fatal("the refused revoke revoked the grant")
	}
}
