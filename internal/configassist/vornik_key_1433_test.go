package configassist

import (
	"testing"

	"vornik.io/vornik/internal/apikey"
)

// GitHub #1433: with a short project id neither part of a Vornik key reached
// the screen's own lengths.
func TestConsultScreen_VornikKey_1433(t *testing.T) {
	const tail = "Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU" // made up
	minted, err := apikey.Generate("ops")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"why is " + minted + " refused?", "why is sk-vornik-ops." + tail + " refused?", "why is sk-swarmd-ops." + tail + " refused?",
		"why is sk-swarmd-ops-" + tail + " refused?", "why is sk-vornik-0123456789ab." + tail + " refused?"} {
		if !questionCarriesSecret(q) {
			t.Errorf("a Vornik key was not screened in %q", q)
		}
	}
	for _, q := range []string{"why is the key sk-vornik-Ab refused?", "where does sk-vornik-… go?"} {
		if questionCarriesSecret(q) {
			t.Errorf("%q was taken for a secret", q)
		}
	}
}
