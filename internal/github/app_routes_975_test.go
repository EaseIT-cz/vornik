package github

// GitHub #975, item 4 ("a verified delivery is bound to its App"): a delivery
// whose repository's route belongs to another App than the one it was
// verified with is refused 401 and counted app_mismatch, for bound
// (registered) routes and hand-made installations alike.

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func pushAs975(ch *Channel, secret, app, repo string, inst int64) int {
	body := []byte(`{"ref":"refs/heads/main","repository":{"full_name":"` + repo + `"},"installation":{"id":` + itoa975(inst) + `}}`)
	req := signedRequest(secret, "push", "d-"+app+"-"+repo, body)
	req.Header.Set("X-GitHub-Hook-Installation-Target-ID", app)
	rec := httptest.NewRecorder()
	ch.HandleWebhook(rec, req)
	return rec.Code
}

func itoa975(n int64) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

func TestAppRoutes975_ADeliveryForAnotherAppsRepositoryIsRefused(t *testing.T) {
	var drops []string
	ch, err := New(Config{WebhookSecret: "secret-a", Registered: true, OnDrop: func(r string) { drops = append(drops, r) }})
	if err != nil {
		t.Fatal(err)
	}
	ch.SetAppSecrets(map[int64]string{11: "secret-a", 22: "secret-b"})
	ch.SetRegisteredRoutes([]RegisteredRoute{
		{Repo: "me/tool", InstallationConfig: InstallationConfig{ProjectID: "p1", InstallationID: 500, AppID: 11}},
		{Repo: "org/service", InstallationConfig: InstallationConfig{ProjectID: "p2", InstallationID: 600, AppID: 22}},
	})
	if got := pushAs975(ch, "secret-a", "11", "me/tool", 500); got != http.StatusOK {
		t.Fatalf("App 11's delivery for its own repository: %d, want 200", got)
	}
	if got := pushAs975(ch, "secret-b", "22", "org/service", 600); got != http.StatusOK {
		t.Fatalf("App 22's delivery for its own repository: %d, want 200", got)
	}
	if got := pushAs975(ch, "secret-b", "22", "me/tool", 500); got != http.StatusUnauthorized {
		t.Fatalf("App 22's delivery naming App 11's repository: %d, want 401", got)
	}
	n := 0
	for _, d := range drops {
		if d == "app_mismatch" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("app_mismatch drops = %d (%v), want 1", n, drops)
	}
}

func TestAppRoutes975_AHandMadeInstallationIsBoundToItsAppToo(t *testing.T) {
	cfg := validConfig() // App 12345, repo acme/api, installation from validConfig
	ch, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ch.SetAppSecrets(map[int64]string{12345: "shhh", 22: "secret-b"})
	inst := cfg.InstallationID
	if got := pushAs975(ch, "secret-b", "22", "acme/api", inst); got != http.StatusUnauthorized {
		t.Fatalf("App 22's delivery naming the hand-made App's repository: %d, want 401", got)
	}
	if got := pushAs975(ch, "shhh", "12345", "acme/api", inst); got != http.StatusOK {
		t.Fatalf("the hand-made App's own delivery: %d, want 200", got)
	}
}

// Review 3190 F2: once deliveries are verified per App, a route that names no
// App is refused rather than acted on by any App.
func TestAppRoutes975_ARouteWithNoAppIsRefusedOnceAppsAreVerified(t *testing.T) {
	ch, err := New(Config{WebhookSecret: "secret-a", Registered: true})
	if err != nil {
		t.Fatal(err)
	}
	ch.SetAppSecrets(map[int64]string{11: "secret-a"})
	ch.SetRegisteredRoutes([]RegisteredRoute{{Repo: "me/tool", InstallationConfig: InstallationConfig{ProjectID: "p1", InstallationID: 500}}})
	if got := pushAs975(ch, "secret-a", "11", "me/tool", 500); got != http.StatusUnauthorized {
		t.Fatalf("a delivery for a route with no App: %d, want 401", got)
	}
}
