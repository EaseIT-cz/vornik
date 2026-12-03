package github

// GitHub #975, item 2: the webhook picks the App by its header (the rule is
// stated in app_secrets_975.go).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func deliverAs(ch *Channel, secret, appHeader string) int {
	req := signedRequest(secret, "ping", "d-1", []byte(`{"zen":"x"}`))
	if appHeader != "" {
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", appHeader)
	}
	rec := httptest.NewRecorder()
	ch.HandleWebhook(rec, req)
	return rec.Code
}

func TestAppSecrets975_TheWebhookVerifiesWithTheDeliveringAppsSecret(t *testing.T) {
	var drops []string
	ch, err := New(Config{WebhookSecret: "secret-a", Registered: true, OnDrop: func(r string) { drops = append(drops, r) }})
	if err != nil {
		t.Fatal(err)
	}
	ch.SetAppSecrets(map[int64]string{11: "secret-a", 22: "secret-b"})

	if got := deliverAs(ch, "secret-b", "22"); got != http.StatusOK {
		t.Fatalf("App B's delivery with B's header: %d, want 200", got)
	}
	if got := deliverAs(ch, "secret-a", "11"); got != http.StatusOK {
		t.Fatalf("App A's delivery with A's header: %d, want 200", got)
	}
	if got := deliverAs(ch, "secret-b", "11"); got != http.StatusUnauthorized {
		t.Fatalf("B's signature under A's header: %d, want 401 (the header picks the secret, the signature decides)", got)
	}
	if got := deliverAs(ch, "secret-a", ""); got != http.StatusUnauthorized {
		t.Fatalf("no App header: %d, want 401", got)
	}
	if got := deliverAs(ch, "secret-a", "33"); got != http.StatusUnauthorized {
		t.Fatalf("an App id no App has: %d, want 401", got)
	}
	if got := deliverAs(ch, "secret-a", "x11"); got != http.StatusUnauthorized {
		t.Fatalf("a malformed App id: %d, want 401", got)
	}
	unknown := 0
	for _, d := range drops {
		if d == "unknown_app" {
			unknown++
		}
	}
	if unknown != 3 {
		t.Fatalf("unknown_app drops = %d (%v), want 3: no header, unknown id, malformed id", unknown, drops)
	}
}

func TestAppSecrets975_ASwappedSetAppliesAtOnce(t *testing.T) {
	ch, err := New(Config{WebhookSecret: "secret-a", Registered: true})
	if err != nil {
		t.Fatal(err)
	}
	ch.SetAppSecrets(map[int64]string{11: "secret-a"})
	if got := deliverAs(ch, "secret-b", "22"); got != http.StatusUnauthorized {
		t.Fatalf("before B is registered: %d, want 401", got)
	}
	ch.SetAppSecrets(map[int64]string{22: "secret-b"}) // A forgotten, B registered
	if got := deliverAs(ch, "secret-b", "22"); got != http.StatusOK {
		t.Fatalf("after the swap, B: %d, want 200", got)
	}
	if got := deliverAs(ch, "secret-a", "11"); got != http.StatusUnauthorized {
		t.Fatalf("after the swap, forgotten A: %d, want 401", got)
	}
}

func TestAppSecrets975_WithNoAppSetTheChannelReadsNoHeader(t *testing.T) {
	ch, err := New(validConfig()) // a hand-made channel, secret "shhh"
	if err != nil {
		t.Fatal(err)
	}
	if got := deliverAs(ch, "shhh", ""); got != http.StatusOK {
		t.Fatalf("hand-made channel without a header: %d, want 200", got)
	}
	if got := deliverAs(ch, "shhh", "999"); got != http.StatusOK {
		t.Fatalf("hand-made channel ignores the header: %d, want 200", got)
	}
}

// A set swapped to empty (every App forgotten) refuses every delivery; it
// never falls back to the channel's one secret, which is the old App's.
func TestAppSecrets975_AnEmptiedSetRefusesRatherThanFallingBack(t *testing.T) {
	ch, err := New(Config{WebhookSecret: "secret-a", Registered: true})
	if err != nil {
		t.Fatal(err)
	}
	for name, emptied := range map[string]map[int64]string{"empty": {}, "nil": nil, "filtered to nothing": {11: "", 0: "x"}} {
		ch.SetAppSecrets(map[int64]string{11: "secret-a"})
		ch.SetAppSecrets(emptied)
		for _, hdr := range []string{"", "11"} {
			if got := deliverAs(ch, "secret-a", hdr); got != http.StatusUnauthorized {
				t.Fatalf("set %s, header %q: %d, want 401 (no fallback to the old App's secret)", name, hdr, got)
			}
		}
	}
}

// Review 0942 F4: deliveries during swaps always see one whole set (run with
// -race): every delivery is answered 200 or 401, never a torn verdict.
func TestAppSecrets975_SwapsDuringDeliveriesAreSafe(t *testing.T) {
	ch, err := New(Config{WebhookSecret: "secret-a", Registered: true})
	if err != nil {
		t.Fatal(err)
	}
	ch.SetAppSecrets(map[int64]string{11: "secret-a"})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			if i%2 == 0 {
				ch.SetAppSecrets(map[int64]string{22: "secret-b"})
			} else {
				ch.SetAppSecrets(map[int64]string{11: "secret-a"})
			}
		}
	}()
	for i := 0; i < 200; i++ {
		if got := deliverAs(ch, "secret-a", "11"); got != http.StatusOK && got != http.StatusUnauthorized {
			t.Fatalf("delivery during a swap: %d", got)
		}
	}
	<-done
}

// Item 3: the App the delivery was verified with travels into the
// installation event, so the bindings record it and an event of one App
// cannot change another's.
func TestAppSecrets975_TheInstallationEventCarriesTheVerifiedApp(t *testing.T) {
	var got []InstallationEvent
	hook := func(_ context.Context, ev InstallationEvent) error { got = append(got, ev); return nil }
	ch, err := New(Config{WebhookSecret: "secret-a", Registered: true, OnInstallationEvent: hook})
	if err != nil {
		t.Fatal(err)
	}
	ch.SetAppSecrets(map[int64]string{11: "secret-a", 22: "secret-b"})
	body := []byte(`{"action":"created","installation":{"id":501},"repositories":[{"full_name":"org/repo"}]}`)
	req := signedRequest("secret-b", "installation", "d-inst", body)
	req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "22")
	rec := httptest.NewRecorder()
	ch.HandleWebhook(rec, req)
	if rec.Code != http.StatusOK || len(got) != 1 {
		t.Fatalf("status %d, events %d", rec.Code, len(got))
	}
	if got[0].AppID != 22 || got[0].InstallationID != 501 {
		t.Fatalf("event = %+v, want App 22's installation 501", got[0])
	}
}

// GitHub #972: the installation event carries the installing account.
func TestInstallation972_TheEventCarriesTheInstallingAccount(t *testing.T) {
	var got []InstallationEvent
	hook := func(_ context.Context, ev InstallationEvent) error { got = append(got, ev); return nil }
	ch, err := New(Config{WebhookSecret: "secret-a", Registered: true, OnInstallationEvent: hook})
	if err != nil {
		t.Fatal(err)
	}
	ch.SetAppSecrets(map[int64]string{11: "secret-a"})
	body := []byte(`{"action":"created","installation":{"id":501,"account":{"login":"Org-X"}},"repositories":[{"full_name":"org-x/repo"}]}`)
	req := signedRequest("secret-a", "installation", "d-acct", body)
	req.Header.Set("X-GitHub-Hook-Installation-Target-ID", "11")
	rec := httptest.NewRecorder()
	ch.HandleWebhook(rec, req)
	if len(got) != 1 || got[0].Account != "Org-X" {
		t.Fatalf("events = %+v", got)
	}
}
