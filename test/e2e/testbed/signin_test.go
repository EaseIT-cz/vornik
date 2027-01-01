//go:build e2e_http

package testbed

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
)

// #1381: three doors of the console that no test had walked through as a
// browser does. In the Community edition the session of a key exchange was
// refused on every page and Sign out answered 404; in both, "Sign in with an
// API key" asked for the key again however right it was.
func TestTheConsolesSignInDoors(t *testing.T) {
	inEachEdition(t, func(t *testing.T, w *World) {
		p := w.SignIn(t, Viewer, Shop)
		if status, body := w.Get(t, p, "/ui/projects/"+Shop); status != 200 || !strings.Contains(body, "Bike shop") {
			t.Errorf("signed in, the shop's page: HTTP %d", status)
		}
		if status, _ := w.Get(t, p, "/ui/projects/"+Garden); status == 200 {
			t.Error("a person of the shop sees the garden")
		}
		if status, _ := w.Get(t, w.SignIn(t, Administrator), "/ui/projects/"+Garden); status != 200 {
			t.Errorf("the administrator does not see the garden: HTTP %d", status)
		}
		if status, _ := w.Post(t, p, "/ui/logout", nil); status != http.StatusFound {
			t.Errorf("sign out: HTTP %d, want a redirect to the sign-in page", status)
		}
		if status, _ := w.Get(t, p, "/ui/projects/"+Shop); status == 200 {
			t.Error("the session still works after signing out")
		}
		for key, want := range map[string]int{w.AdminKey: 200, "sk-vornik-wrong": 401} {
			status, header := signInWithKey(t, w, key)
			if status != want {
				t.Errorf("sign in with the key %.12s…: HTTP %d, want %d", key, status, want)
			}
			// Without a challenge the browser never asks again after a typing error.
			if want == 401 && !strings.HasPrefix(header.Get("WWW-Authenticate"), "Basic") {
				t.Error("a wrong key is not asked for again")
			}
		}
	})
}

// signInWithKey follows the sign-in page's link as a browser does: open it,
// and when asked, send the key as the password and follow every redirect.
func signInWithKey(t *testing.T, w *World, key string) (int, http.Header) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar, Transport: client.Transport}
	open := func(u string, withKey bool) *http.Response {
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		if withKey {
			req.SetBasicAuth("me", key)
		}
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp
	}
	asked := open(w.URL+"/ui/login?method=key&next="+url.QueryEscape("/ui/projects/"+Shop), false)
	if asked.StatusCode != 401 {
		t.Fatalf("the key sign-in did not ask for a key: HTTP %d", asked.StatusCode)
	}
	resp := open(asked.Request.URL.String(), true)
	return resp.StatusCode, resp.Header
}
