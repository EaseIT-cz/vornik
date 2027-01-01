package api

import (
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1187: an unverified address says so explicitly; an absent field
// could be read either way.
func TestAccountJSON1187_CarriesTheAddressAndItsState(t *testing.T) {
	b, err := json.Marshal(toAccountJSON(persistence.UserAdminView{UserID: "u1", Identities: []persistence.UserIdentityRef{
		{Channel: "vornikcloud", ExternalID: "sub-1", Email: "ada@acme.example", EmailVerified: true},
		{Channel: "other", ExternalID: "sub-2", Email: "eve@acme.example"},
	}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"email":"ada@acme.example","emailVerified":true`, `"email":"eve@acme.example","emailVerified":false`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s lacks %s", b, want)
		}
	}
}
