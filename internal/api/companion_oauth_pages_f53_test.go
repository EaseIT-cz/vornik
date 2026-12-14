package api

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// LLD 25 F5.3 (GitHub #1031): with the console renderer installed, the
// consent page and the error page are drawn by it from the data the api
// handler built after its checks; when it fails, the plain page is served.

type recordingRenderer struct {
	pages []string
	data  []any
	fail  bool
}

func (r *recordingRenderer) render(w http.ResponseWriter, status int, name string, data any) error {
	if r.fail {
		return errors.New("console unavailable")
	}
	r.pages, r.data = append(r.pages, name), append(r.data, data)
	w.WriteHeader(status)
	_, _ = w.Write([]byte("console:" + name))
	return nil
}

func TestOAuthPagesF53_ConsentDrawnByTheConsole(t *testing.T) {
	e := newOAuthEnv673(t)
	r := &recordingRenderer{}
	e.s.SetOAuthPageRenderer(r.render)
	client := e.register()
	b := e.browser()
	b.start(client)
	if len(r.pages) == 0 || r.pages[len(r.pages)-1] != "oauth_consent.html" {
		t.Fatalf("pages drawn: %v", r.pages)
	}
	page, ok := r.data[len(r.data)-1].(OAuthConsentPage)
	if !ok || page.Title != "Connect an app to Vornik MCP" || page.Flow == "" || page.CSRF == "" || page.App != "Claude" {
		t.Fatalf("consent data: %+v", r.data[len(r.data)-1])
	}
	// The error page too, with its status.
	rec := b.get(strings.Replace(authorizeURL673(client, "s"), url.QueryEscape(cb673), url.QueryEscape("https://evil.example/cb"), 1))
	if rec.Code != http.StatusBadRequest || r.pages[len(r.pages)-1] != "oauth_message.html" || rec.Header().Get("Location") != "" {
		t.Fatalf("error page: %d %v", rec.Code, r.pages)
	}
}

// The headers the consent handler sets before rendering reach the response
// when the console draws the page (review bb09 F5).
func TestOAuthPagesF53_ConsentHeadersSurviveTheRenderer(t *testing.T) {
	e := newOAuthEnv673(t)
	e.s.SetOAuthPageRenderer((&recordingRenderer{}).render)
	client := e.register()
	b := e.browser()
	rec := b.get(authorizeURL673(client, "st-1"))
	u, _ := url.Parse(rec.Header().Get("Location"))
	rec = b.get(oauthConsentPath + "?flow=" + u.Query().Get("flow"))
	for h, want := range map[string]string{"Cache-Control": "no-store", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer"} {
		if got := rec.Header().Get(h); got != want {
			t.Errorf("%s = %q, want %q", h, got, want)
		}
	}
	if !strings.Contains(rec.Body.String(), "console:oauth_consent.html") {
		t.Fatalf("the console did not draw the consent page: %q", rec.Body.String())
	}
}

// A failing renderer falls back on the consent page too (review bb09 F5).
func TestOAuthPagesF53_ConsentFallsBackWhenTheRendererFails(t *testing.T) {
	e := newOAuthEnv673(t)
	e.s.SetOAuthPageRenderer((&recordingRenderer{fail: true}).render)
	client := e.register()
	b := e.browser()
	rec := b.get(authorizeURL673(client, "st-1"))
	u, _ := url.Parse(rec.Header().Get("Location"))
	rec = b.get(oauthConsentPath + "?flow=" + u.Query().Get("flow"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `action="/oauth/consent"`) {
		t.Fatalf("consent fallback: %d %q", rec.Code, rec.Body.String())
	}
}

func TestOAuthPagesF53_AFailingRendererFallsBackToThePlainPage(t *testing.T) {
	e := newOAuthEnv673(t)
	e.s.SetOAuthPageRenderer((&recordingRenderer{fail: true}).render)
	client := e.register()
	rec := e.browser().get(strings.Replace(authorizeURL673(client, "s"), url.QueryEscape(cb673), url.QueryEscape("https://evil.example/cb"), 1))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "<!doctype html>") {
		t.Fatalf("fallback: %d %q", rec.Code, rec.Body.String())
	}
}
