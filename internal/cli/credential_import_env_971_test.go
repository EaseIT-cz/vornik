package cli

import (
	"bytes"
	"strings"
	"testing"
)

// GitHub #971. Found at production (operator, CE 2026.12.0): import-env
// --apply stored nothing (every PUT refused as Enterprise-only) and still
// said the daemon's values were "equal to the stored ones". Lower because:
// the verb's output after the PUTs is exactly this helper's.
func TestImportEnvResult_971_NothingStoredSaysNothingAboutStoredValues(t *testing.T) {
	var buf bytes.Buffer
	printImportEnvResult(&buf, nil, []string{"FOO: not stored (Enterprise-only feature); its line stays"})
	if got := buf.String(); strings.Contains(got, "equal to the stored ones") || !strings.Contains(got, "stored 0 credential(s)") {
		t.Fatalf("output = %q", got)
	}
	buf.Reset()
	printImportEnvResult(&buf, []string{"FOO"}, nil)
	if !strings.Contains(buf.String(), "equal to the stored ones") {
		t.Fatalf("with a stored name the note prints: %q", buf.String())
	}
}
