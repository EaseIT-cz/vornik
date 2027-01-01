package forge

import "testing"

// GitHub #1433: a diff that adds a Vornik key is masked before a model reads it.
func TestMask1433_AVornikKeyInADiff(t *testing.T) {
	const head = "diff --git a/k b/k\n--- /dev/null\n+++ b/k\n@@ -0,0 +1,2 @@\n+key: "
	masked, counts, err := maskDiff(detector801(t), []byte(head+"sk-vornik-ops.Ab3-Cd5_Ef7Gh9Ij1Kl3Mn5Op7Qr9StU\n+after\n"))
	if err != nil {
		t.Fatal(err)
	}
	if want := head + "[REDACTED:vornik_api_key]\n+after\n"; string(masked) != want || counts["vornik_api_key"] != 1 {
		t.Errorf("counts %v, masked diff\n%s", counts, masked)
	}
}
