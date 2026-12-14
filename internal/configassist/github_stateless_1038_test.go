package configassist

import (
	"encoding/base64"
	"strings"
	"testing"
)

// GitHub #1038: a question carrying a stateless installation token is
// screened, whatever its segment lengths.
func TestConsultScreen_StatelessGitHubToken_1038(t *testing.T) {
	seg := func(n int) string { return base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("Ab3", n))) }
	tok := "ghs_" + seg(6) + "." + seg(9) + "." + seg(9) // short segments: below the 40-character catch-all
	if !questionCarriesSecret("why does " + tok + " fail?") {
		t.Fatal("a stateless installation token was not screened")
	}
}
