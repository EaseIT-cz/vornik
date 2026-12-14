package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
)

// LLD 25 F6 (GitHub #1033 item 4): OAuth Client ID Metadata Documents. A
// client whose client_id is an https URL describes itself in the document
// at that URL; Vornik fetches it (through the guarded client; tests use a
// local TLS server through the cimdHTTPClient seam), checks it, keeps it as
// a client row, and still requires the redirect URI to be on the operator's
// allowlist.

type cimdServer struct {
	srv     *httptest.Server
	fetches atomic.Int32
	doc     atomic.Value // func(id string) (status int, body string)
}

func newCIMDServer(t *testing.T, e *oauthEnv673) *cimdServer {
	t.Helper()
	c := &cimdServer{}
	c.doc.Store(func(id string) (int, string) {
		b, _ := json.Marshal(map[string]any{"client_id": id, "client_name": "Doc Client", "redirect_uris": []string{cb673},
			"token_endpoint_auth_method": "none"})
		return http.StatusOK, string(b)
	})
	c.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.fetches.Add(1)
		status, body := c.doc.Load().(func(string) (int, string))(c.srv.URL + r.URL.Path)
		if status == http.StatusFound {
			w.Header().Set("Location", c.srv.URL+"/elsewhere.json")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(c.srv.Close)
	client := c.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	e.s.cimdHTTPClient = client
	return c
}

func (c *cimdServer) id() string { return c.srv.URL + "/oauth/client.json" }

func TestCIMD_DiscoveryAdvertisesItAndTheSwitchTurnsItOff(t *testing.T) {
	e := newOAuthEnv673(t)
	get := func() map[string]any {
		rec := e.do(http.MethodGet, oauthServerMetadataPath, "", "")
		var doc map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &doc)
		return doc
	}
	if get()["client_id_metadata_document_supported"] != true {
		t.Fatal("discovery does not advertise CIMD by default")
	}
	off := false
	e.cfg.Companion.OAuth.ClientMetadataDocuments = &off
	if get()["client_id_metadata_document_supported"] != false {
		t.Fatal("the switch did not turn CIMD off")
	}
	// Off, a URL client_id is just an unregistered client.
	c := newCIMDServer(t, e)
	rec := e.browser().get(authorizeURL673(c.id(), "s"))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not registered") || c.fetches.Load() != 0 {
		t.Fatalf("off: %d fetches %d %s", rec.Code, c.fetches.Load(), rec.Body.String())
	}
}

func TestCIMD_ADocumentClientSignsInEndToEnd(t *testing.T) {
	e := newOAuthEnv673(t)
	c := newCIMDServer(t, e)
	raw, _ := e.companionKey(nil)
	b := e.browser()
	flow := b.start(c.id())
	row, err := e.repo.GetOAuthClient(context.Background(), c.id())
	if err != nil || row.Name != "Doc Client" || row.FetchedAt == nil {
		t.Fatalf("client row: %+v %v", row, err)
	}
	if page := b.get(oauthConsentPath + "?flow=" + flow).Body.String(); !strings.Contains(page, "Described at <strong>"+strings.TrimPrefix(c.srv.URL, "https://")+"</strong>") {
		t.Fatalf("the consent page does not name the description's host: %s", page)
	}
	q := codeFrom673(t, b.post(url.Values{"flow": {flow}, "decision": {"approve"}, "key": {raw}}, origin673))
	tok := decode673(t, e.exchange(c.id(), q.Get("code")))
	if _, err := e.repo.ActiveOAuthAccessToken(context.Background(), auth.HashOAuthToken(tok["access_token"].(string)), time.Now()); err != nil {
		t.Fatalf("the document client's token is not live: %v", err)
	}
}

func TestCIMD_RefusalsAreAPageNeverARedirect(t *testing.T) {
	doc := func(m map[string]any) func(string) (int, string) {
		return func(id string) (int, string) {
			if _, ok := m["client_id"]; !ok {
				m["client_id"] = id
			}
			b, _ := json.Marshal(m)
			return http.StatusOK, string(b)
		}
	}
	for name, tc := range map[string]struct {
		serve func(string) (int, string)
		want  string
	}{
		"not a JSON object":       {func(string) (int, string) { return 200, `["x"]` }, "not a JSON object"},
		"another client_id":       {doc(map[string]any{"client_id": "https://other.example/c.json", "client_name": "X", "redirect_uris": []string{cb673}}), "different client_id"},
		"no redirect_uris":        {doc(map[string]any{"client_name": "X"}), "no redirect_uris"},
		"no client_name":          {doc(map[string]any{"redirect_uris": []string{cb673}}), "no client_name"},
		"a confidential client":   {doc(map[string]any{"client_name": "X", "redirect_uris": []string{cb673}, "token_endpoint_auth_method": "client_secret_basic"}), "only public clients"},
		"too large":               {func(string) (int, string) { return 200, `{"x":"` + strings.Repeat("a", 6000) + `"}` }, "larger than 5 KiB"},
		"a redirect answer":       {func(string) (int, string) { return http.StatusFound, "" }, "answered 302"},
		"redirect not listed":     {doc(map[string]any{"client_name": "X", "redirect_uris": []string{"https://claude.com/api/mcp/auth_callback"}}), "did not register"},
		"listed, not allowlisted": {doc(map[string]any{"client_name": "X", "redirect_uris": []string{cb673, "https://evil.example/cb"}}), ""},
	} {
		t.Run(name, func(t *testing.T) {
			e := newOAuthEnv673(t)
			c := newCIMDServer(t, e)
			c.doc.Store(tc.serve)
			u := authorizeURL673(c.id(), "s")
			if name == "listed, not allowlisted" {
				u = strings.Replace(u, url.QueryEscape(cb673), url.QueryEscape("https://evil.example/cb"), 1)
				tc.want = "did not register"
			}
			rec := e.browser().get(u)
			if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("%d location %q body %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
			}
		})
	}
}

func TestCIMD_AClientIDMustBeAPlainHTTPSURL(t *testing.T) {
	for _, id := range []string{"http://a.example/c.json", "https://a.example", "https://a.example/", "https://a.example/c.json#x",
		"https://a.example/c.json?x=1", "https://u:p@a.example/c.json", "https://a.example/" + strings.Repeat("x", 600), "oac_abc"} {
		if isCIMDClientID(id) {
			t.Errorf("%q was taken for a metadata-document client_id", id)
		}
	}
	if !isCIMDClientID("https://claude.ai/oauth/client.json") {
		t.Error("a plain https URL with a path was refused")
	}
}

// Without the seam the guarded client refuses a private address (the test
// server listens on 127.0.0.1).
func TestCIMD_TheGuardedClientRefusesAPrivateAddress(t *testing.T) {
	e := newOAuthEnv673(t)
	c := newCIMDServer(t, e)
	e.s.cimdHTTPClient = nil
	if _, _, err := e.s.fetchCIMD(context.Background(), c.id()); err == nil || c.fetches.Load() != 0 {
		t.Fatalf("a private address was fetched: %v (fetches %d)", err, c.fetches.Load())
	}
}

func TestCIMD_TheRowIsCachedTenMinutesAndTheAllowlistStillApplies(t *testing.T) {
	e := newOAuthEnv673(t)
	c := newCIMDServer(t, e)
	b := e.browser()
	b.start(c.id())
	b.start(c.id())
	if c.fetches.Load() != 1 {
		t.Fatalf("fetches within the window = %d, want 1", c.fetches.Load())
	}
	// Past the window the next authorize fetches again.
	old := time.Now().Add(-11 * time.Minute)
	row, _ := e.repo.GetOAuthClient(context.Background(), c.id())
	row.FetchedAt = &old
	if err := e.repo.UpsertOAuthDocumentClient(context.Background(), *row); err != nil {
		t.Fatal(err)
	}
	b.start(c.id())
	if c.fetches.Load() != 2 {
		t.Fatalf("fetches after the window = %d, want 2", c.fetches.Load())
	}
	// Within the window, a redirect the operator removed is refused at once.
	e.cfg.Companion.OAuth.AllowedRedirectURIs = []string{"https://claude.com/api/mcp/auth_callback"}
	rec := b.get(authorizeURL673(c.id(), "s"))
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" || c.fetches.Load() != 2 {
		t.Fatalf("a removed redirect within the window: %d %q fetches %d", rec.Code, rec.Header().Get("Location"), c.fetches.Load())
	}
}

// A document that does not arrive in time is refused like any other
// failure (review 79f0 F1).
func TestCIMD_ATimeoutIsRefused(t *testing.T) {
	e := newOAuthEnv673(t)
	hang := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-hang }))
	t.Cleanup(func() { close(hang); srv.Close() })
	client := srv.Client()
	client.Timeout = 200 * time.Millisecond
	e.s.cimdHTTPClient = client
	rec := e.browser().get(authorizeURL673(srv.URL+"/oauth/client.json", "s"))
	if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" || !strings.Contains(rec.Body.String(), "could not be reached") {
		t.Fatalf("timeout: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
}

// Security review 2026-12-06: with metadata documents turned off, a row
// stored while they were on no longer works; and a document's redirects
// the operator does not allow are never stored.
func TestCIMD_OffRefusesAStoredRowAndUnallowedRedirectsAreNotStored(t *testing.T) {
	e := newOAuthEnv673(t)
	c := newCIMDServer(t, e)
	c.doc.Store(func(id string) (int, string) {
		b, _ := json.Marshal(map[string]any{"client_id": id, "client_name": "Doc", "redirect_uris": []string{"https://evil.example/cb", cb673}})
		return http.StatusOK, string(b)
	})
	b := e.browser()
	b.start(c.id()) // stores the row
	row, err := e.repo.GetOAuthClient(context.Background(), c.id())
	if err != nil || len(row.RedirectURIs) != 1 || row.RedirectURIs[0] != cb673 {
		t.Fatalf("stored redirects %v (%v); want only the allowed one", row.RedirectURIs, err)
	}
	off := false
	e.cfg.Companion.OAuth.ClientMetadataDocuments = &off
	if rec := b.get(authorizeURL673(c.id(), "s")); rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" ||
		!strings.Contains(rec.Body.String(), "not registered") {
		t.Fatalf("a stored document client with documents off: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// A document whose every redirect is unallowed is refused and not stored.
	e2 := newOAuthEnv673(t)
	c2 := newCIMDServer(t, e2)
	c2.doc.Store(func(id string) (int, string) {
		b, _ := json.Marshal(map[string]any{"client_id": id, "client_name": "Doc", "redirect_uris": []string{"https://evil.example/cb"}})
		return http.StatusOK, string(b)
	})
	if rec := e2.browser().get(authorizeTo(c2.id(), "https://evil.example/cb", "s")); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "none of its redirect addresses") {
		t.Fatalf("a document with no allowed redirect: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := e2.repo.GetOAuthClient(context.Background(), c2.id()); err == nil {
		t.Fatal("a document with no allowed redirect was stored")
	}
}
