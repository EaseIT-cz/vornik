package companionauth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// LLD 25 F4.1 A (GitHub #1024): the key file's sign-in, refreshed under a
// lock, crash-safe through <path>.next.

func plainLoad(path string) (string, error) {
	b, err := os.ReadFile(path)
	return strings.TrimSpace(string(b)), err
}

type fakeToken struct {
	srv       *httptest.Server
	refreshes atomic.Int32
}

func newFakeToken(t *testing.T) *fakeToken {
	f := &fakeToken{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.URL.Path == "/oauth/token" && r.PostForm.Get("grant_type") == "refresh_token" {
			n := f.refreshes.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "vo_at_new" + string('0'+n),
				"refresh_token": "vo_rt_new" + string('0'+n), "expires_in": 3600})
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "invalid_request"})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func writeFile(t *testing.T, path string, f File) {
	t.Helper()
	b, _ := json.Marshal(f)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestToken_AKeyFilePassesThrough(t *testing.T) {
	path := filepath.Join(t.TempDir(), "default.key")
	_ = os.WriteFile(path, []byte("sk-vornik-abc\n"), 0o600)
	got, err := Token(context.Background(), path, plainLoad, http.DefaultClient, time.Now)
	if err != nil || got != "sk-vornik-abc" {
		t.Fatalf("Token = %q, %v", got, err)
	}
}

func TestToken_AFreshAccessTokenIsReusedAndAStaleOneRefreshed(t *testing.T) {
	ft := newFakeToken(t)
	path := filepath.Join(t.TempDir(), "default.key")
	now := time.Now()
	writeFile(t, path, File{Kind: "oauth", URL: ft.srv.URL, ClientID: "oac_1", AccessToken: "vo_at_old",
		AccessExpiresAt: now.Add(10 * time.Minute), RefreshToken: "vo_rt_old"})
	if got, _ := Token(context.Background(), path, plainLoad, ft.srv.Client(), func() time.Time { return now }); got != "vo_at_old" || ft.refreshes.Load() != 0 {
		t.Fatalf("a fresh token was not reused: %q, refreshes %d", got, ft.refreshes.Load())
	}
	later := now.Add(9*time.Minute + 30*time.Second) // 30 s left: refresh
	got, err := Token(context.Background(), path, plainLoad, ft.srv.Client(), func() time.Time { return later })
	if err != nil || got != "vo_at_new1" || ft.refreshes.Load() != 1 {
		t.Fatalf("refresh: %q %v (refreshes %d)", got, err, ft.refreshes.Load())
	}
	content, _ := plainLoad(path)
	f, _ := Parse(content)
	if f.RefreshToken != "vo_rt_new1" || f.AccessToken != "vo_at_new1" {
		t.Fatalf("the rotated pair was not stored: %+v", f)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode %v, want 0600", fi.Mode().Perm())
	}
	if _, err := os.Stat(path + ".next"); !os.IsNotExist(err) {
		t.Fatal("a .next file was left behind")
	}
}

// A crash after the server rotated the refresh token and before the rename
// leaves <path>.next; the next caller renames it into place first, so the
// rotated pair is not lost (presenting the old refresh token would be reuse).
func TestToken_ALeftoverNextIsRecoveredFirst(t *testing.T) {
	ft := newFakeToken(t)
	path := filepath.Join(t.TempDir(), "default.key")
	now := time.Now()
	writeFile(t, path, File{Kind: "oauth", URL: ft.srv.URL, ClientID: "oac_1", AccessToken: "vo_at_dead",
		AccessExpiresAt: now.Add(-time.Hour), RefreshToken: "vo_rt_spent"})
	writeFile(t, path+".next", File{Kind: "oauth", URL: ft.srv.URL, ClientID: "oac_1", AccessToken: "vo_at_rotated",
		AccessExpiresAt: now.Add(time.Hour), RefreshToken: "vo_rt_rotated"})
	got, err := Token(context.Background(), path, plainLoad, ft.srv.Client(), func() time.Time { return now })
	if err != nil || got != "vo_at_rotated" || ft.refreshes.Load() != 0 {
		t.Fatalf("Token = %q, %v (refreshes %d); want the recovered access token and no refresh", got, err, ft.refreshes.Load())
	}
}

func TestLogin_RefusesToReplaceAKeyWithoutForce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "default.key")
	_ = os.WriteFile(path, []byte("sk-vornik-abc"), 0o600)
	var out bytes.Buffer
	err := Login(context.Background(), LoginOptions{URL: "http://unused.invalid", Path: path, Load: plainLoad,
		HTTP: http.DefaultClient, Out: &out, Now: time.Now, Sleep: func(context.Context, time.Duration) error { return nil }})
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("login over a key: %v", err)
	}
	if got, _ := plainLoad(path); got != "sk-vornik-abc" {
		t.Fatalf("the key was changed to %q", got)
	}
}

// A sign-in that fails (here, declined) leaves the old sign-in in place.
func TestLogin_AFailedSignInKeepsTheOldTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/oauth/device_authorization":
			_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "vo_dc_x", "user_code": "ABCD-EFGH",
				"verification_uri": "http://x/oauth/device", "expires_in": 600, "interval": 5})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "access_denied"})
		}
	}))
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "default.key")
	writeFile(t, path, File{Kind: "oauth", URL: srv.URL, ClientID: "oac_keep", AccessToken: "vo_at_keep",
		AccessExpiresAt: time.Now().Add(time.Hour), RefreshToken: "vo_rt_keep"})
	var out bytes.Buffer
	err := Login(context.Background(), LoginOptions{URL: srv.URL, Path: path, Load: plainLoad, HTTP: srv.Client(), Out: &out,
		Now: time.Now, Sleep: func(context.Context, time.Duration) error { return nil }})
	if err == nil || !strings.Contains(err.Error(), "declined") {
		t.Fatalf("a declined login: %v", err)
	}
	content, _ := plainLoad(path)
	if f, _ := Parse(content); f == nil || f.RefreshToken != "vo_rt_keep" {
		t.Fatalf("a failed sign-in replaced the old tokens: %s", content)
	}
	if !strings.Contains(out.String(), "ABCD-EFGH") {
		t.Fatalf("the code was not printed: %q", out.String())
	}
}

// The lock's invariant (review 00ef F1): eight concurrent callers with a
// stale access token produce exactly one refresh, and all get the new token.
// Without the lock each would present the same refresh token, which the
// server reads as reuse.
func TestToken_ConcurrentCallersRefreshOnce(t *testing.T) {
	ft := newFakeToken(t)
	path := filepath.Join(t.TempDir(), "default.key")
	now := time.Now()
	writeFile(t, path, File{Kind: "oauth", URL: ft.srv.URL, ClientID: "oac_1", AccessToken: "vo_at_old",
		AccessExpiresAt: now.Add(-time.Minute), RefreshToken: "vo_rt_old"})
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got[i], _ = Token(context.Background(), path, plainLoad, ft.srv.Client(), func() time.Time { return now })
		}(i)
	}
	wg.Wait()
	if ft.refreshes.Load() != 1 {
		t.Fatalf("refreshes = %d, want exactly 1", ft.refreshes.Load())
	}
	for i, g := range got {
		if g != "vo_at_new1" {
			t.Fatalf("caller %d got %q, want the one refreshed token", i, g)
		}
	}
}

// A .next that is a symlink, has another mode, does not parse, or signs in
// to another client is removed, not renamed over the key file (review 00ef
// F2).
func TestToken_ABadNextIsRemoved(t *testing.T) {
	ft := newFakeToken(t)
	for name, plant := range map[string]func(string){
		"symlink": func(next string) { _ = os.Symlink("/etc/hostname", next) },
		"world mode": func(next string) {
			_ = os.WriteFile(next, []byte(`{"kind":"oauth","url":"`+ft.srv.URL+`","client_id":"oac_1","refresh_token":"x"}`), 0o644)
		},
		"garbage": func(next string) { _ = os.WriteFile(next, []byte("not json"), 0o600) },
		"other client": func(next string) {
			_ = os.WriteFile(next, []byte(`{"kind":"oauth","url":"`+ft.srv.URL+`","client_id":"oac_other","refresh_token":"x"}`), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "default.key")
			now := time.Now()
			writeFile(t, path, File{Kind: "oauth", URL: ft.srv.URL, ClientID: "oac_1", AccessToken: "vo_at_keep",
				AccessExpiresAt: now.Add(time.Hour), RefreshToken: "vo_rt_keep"})
			plant(path + ".next")
			got, err := Token(context.Background(), path, plainLoad, ft.srv.Client(), func() time.Time { return now })
			if err != nil || got != "vo_at_keep" {
				t.Fatalf("Token = %q, %v; want the key file's own token", got, err)
			}
			if _, err := os.Lstat(path + ".next"); !os.IsNotExist(err) {
				t.Fatal("the bad .next was left in place")
			}
		})
	}
}
