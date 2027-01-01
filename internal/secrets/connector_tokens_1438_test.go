package secrets_test

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/secrets"
)

// GitHub #1438 (found at: review, observed at production): the connector's
// sign-in tokens and call tickets were masked by the entropy rule only, which
// never blocks and which `secrets scan-history` skips by default.

const connectorMark1438 = "[REDACTED:vornik_connector_token]"

func named1438(t *testing.T, body string) string {
	t.Helper()
	det, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		t.Fatal(err)
	}
	// Without the entropy rule: only a named pattern may find them.
	return string(secrets.Redact([]byte(body), secrets.DropHeuristic(det.Scan([]byte(body)))))
}

func TestConnectorToken_EveryKindIsKnownByName_1438(t *testing.T) {
	for _, prefix := range []string{auth.CompanionAccessTokenPrefix, auth.CompanionRefreshTokenPrefix, auth.CompanionTicketPrefix} {
		for range 300 { // the random part may begin or end with a dash or an underscore
			b := make([]byte, 32) // as randomToken and companionToolCallTicket mint them
			if _, err := rand.Read(b); err != nil {
				t.Fatal(err)
			}
			token := prefix + base64.RawURLEncoding.EncodeToString(b)
			if got, want := named1438(t, "Authorization: Bearer "+token+", sent"), "Authorization: Bearer "+connectorMark1438+", sent"; got != want {
				t.Fatalf("a token that begins with %s stayed: %d characters left", prefix, len(got))
			}
		}
	}
}

// In JSON text a line break before the token is \n, whose n touches it.
func TestConnectorToken_InJSONText_1438(t *testing.T) {
	raw, err := json.Marshal(map[string]string{"out": "token:\nvo_rt_" + strings.Repeat("Ab3-Cd5_", 6) + "\nend"})
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]string
	if err := json.Unmarshal([]byte(named1438(t, string(raw))), &back); err != nil {
		t.Fatalf("redaction broke the JSON: %v", err)
	}
	if want := "token:\n" + connectorMark1438 + "\nend"; back["out"] != want {
		t.Errorf("got %q, want %q", back["out"], want)
	}
}

func TestConnectorToken_LookAlikesAreKept_1438(t *testing.T) {
	for name, body := range map[string]string{
		"prefix in a document": "an access token begins with vo_at_, a ticket with vo_tk_",
		"placeholder":          "Bearer vo_at_<token>",
		"too short":            "vo_at_" + strings.Repeat("a1", 21),
		"another kind":         "vo_xx_" + strings.Repeat("a", 43),
	} {
		if got := named1438(t, body); got != body {
			t.Errorf("%s: got %q", name, got)
		}
	}
}
