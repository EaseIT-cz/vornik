package forge

import (
	"crypto/rand"
	"encoding/pem"
	"strings"
	"testing"
)

// GitHub #1426: a private key is one finding over many lines. The masked diff
// keeps every line, so a finding on a line after the key is still placed right.
func TestMask1426_APrivateKeyKeepsTheDiffsLines(t *testing.T) {
	der := make([]byte, 600)
	if _, err := rand.Read(der); err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der}))
	// Header lines and an empty line, which some tools write without a mark.
	key = strings.Replace(key, "-----\n", "-----\nProc-Type: 4,ENCRYPTED\n\n", 1)
	lines := strings.Split(strings.TrimSuffix(key, "\n"), "\n")
	diff := "diff --git a/k b/k\n--- /dev/null\n+++ b/k\n@@ -0,0 +1,16 @@\n+" + strings.Join(lines, "\n+") + "\n+after\n"
	diff = strings.Replace(diff, "ENCRYPTED\n+\n", "ENCRYPTED\n\n", 1)

	masked, counts, err := maskDiff(detector801(t), []byte(diff))
	if err != nil {
		t.Fatal(err)
	}
	mark := "+[REDACTED:private_key_block]\n"
	want := "diff --git a/k b/k\n--- /dev/null\n+++ b/k\n@@ -0,0 +1,16 @@\n" + strings.Repeat(mark, 2) + "\n" + strings.Repeat(mark, len(lines)-3) + "+after\n"
	if string(masked) != want {
		t.Errorf("masked diff\n%s\nwant\n%s", masked, want)
	}
	if counts["private_key_block"] != len(lines)-1 {
		t.Errorf("counts = %v, want one for each of the %d masked lines", counts, len(lines)-1)
	}
}
