package report

import (
	"encoding/base64"
	"strings"
	"testing"
)

// GitHub #1038: the key-shape net withholds a line carrying a stateless
// installation token (it matched only up to the first dot before).
func TestKeyShapes_StatelessGitHubToken_1038(t *testing.T) {
	seg := func(n int) string { return base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("x", n))) }
	tok := "ghs_" + seg(27) + "." + seg(260) + "." + seg(128)
	m := reKeyShapes.FindString("token " + tok + " end")
	if m != tok {
		t.Fatalf("matched %d of %d characters", len(m), len(tok))
	}
}
