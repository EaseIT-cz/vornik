package approverdevice

import "testing"

// GitHub #1433: a command that waits for approval is shown without the key.
func TestHostActionMask_VornikKey_1433(t *testing.T) {
	if got := (&Service{}).mask("curl -H 'X-API-Key: sk-vornik-ops.Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU' https://vornik.example"); got != "curl -H 'X-API-Key: [REDACTED:vornik_api_key]' https://vornik.example" {
		t.Errorf("got %q", got)
	}
}
