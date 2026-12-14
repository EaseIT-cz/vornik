package secrets

import (
	"encoding/base64"
	"strings"
	"testing"
)

// GitHub #1038: GitHub App installation tokens now use a stateless,
// JWT-shaped format: ghs_ then three base64url segments joined by two
// dots, about 520 characters, length varying. The legacy rule (36
// alphanumerics then a word boundary) did not match them at all.

// statelessGHS builds a realistic stateless installation token.
func statelessGHS() string {
	seg := func(n int, fill string) string {
		return base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat(fill, n)))
	}
	return "ghs_" + seg(27, `{"alg":"RS256","typ":"JWT"}`[:1]) + "." + seg(260, "p") + "." + seg(128, "s")
}

func TestGitHubStatelessToken_DetectedAndFullyRedacted_1038(t *testing.T) {
	tok := statelessGHS()
	if len(tok) < 400 || strings.Count(tok, ".") != 2 {
		t.Fatalf("sample is not stateless-shaped: %d chars", len(tok))
	}
	d := newDefaultDetector(t)
	for _, body := range []string{"token=" + tok, "Authorization: Bearer " + tok, "see " + tok + ". Next sentence."} {
		findings := d.Scan([]byte(body))
		red := string(Redact([]byte(body), findings))
		if strings.Contains(red, "ghs_") {
			t.Fatalf("the token prefix survived: %q", red)
		}
		for _, part := range strings.Split(strings.TrimPrefix(tok, "ghs_"), ".") {
			if strings.Contains(red, part) {
				t.Fatalf("a segment of the token survived redaction in %q", body)
			}
		}
	}
	// The legacy shape still matches.
	if len(d.Scan([]byte("ghs_"+strings.Repeat("a", 36)))) == 0 {
		t.Fatal("the legacy 36-character token is no longer detected")
	}
}
