package cli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub #1187: list and show print the address beside the name, with whether
// the provider verified it.
func TestAccount1187_ShowsTheAddressAndItsState(t *testing.T) {
	const ada = `{"id":"u1","displayName":"Ada","identities":[{"channel":"vornikcloud","externalId":"s1","email":"ada@acme.example","emailVerified":true}]}`
	const eve = `{"id":"u2","displayName":"Eve","identities":[{"channel":"vornikcloud","externalId":"s2","email":"eve@acme.example","emailVerified":false}]}`
	const bob = `{"id":"u3","displayName":"Bob","identities":[{"channel":"telegram","externalId":"7"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/u2") {
			_, _ = w.Write([]byte(`{"account":` + eve + `}`))
			return
		}
		_, _ = w.Write([]byte(`{"accounts":[` + ada + `,` + eve + `,` + bob + `]}`))
	}))
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)

	out, err := captureStdoutFunc(t, func() error { return runAccountList(nil, nil) })
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("output:\n%s", out)
	}
	for i, want := range []string{"NAME EMAIL ROLE", "Ada ada@acme.example (verified) awaiting", "Eve eve@acme.example (not verified) awaiting", "Bob - awaiting"} {
		if got := strings.Join(strings.Fields(lines[i]), " "); !strings.Contains(got, want) {
			t.Errorf("line %d = %q, want %q", i, got, want)
		}
	}
	out, err = captureStdoutFunc(t, func() error { return runAccountShow(nil, []string{"u2"}) })
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(strings.Fields(out), " "); !strings.Contains(got, "name Eve email eve@acme.example (not verified) role") {
		t.Errorf("show = %q", got)
	}
}
