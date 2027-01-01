package subjectstore

import "testing"

// GitHub #1433: found while the owner export was reviewed (#1431): both key
// forms passed the scrub unchanged.
func TestExportText_VornikKey_1433(t *testing.T) {
	const tail = "Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU" // made up
	got := redactExportText(defaultExportDetector(), "old sk-swarmd-ops-"+tail+", new sk-vornik-ops."+tail+", shown as sk-vornik-op")
	if want := "old [REDACTED:vornik_api_key], new [REDACTED:vornik_api_key], shown as sk-vornik-op"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
