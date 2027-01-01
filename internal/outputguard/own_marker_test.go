package outputguard

import (
	"strings"
	"testing"
)

// Found at: production, 2026-12-26, in scan-history; the guard runs the same rule
// itself. It matched the words of its own marker, so a model that read a text
// redacted before got 40 more characters of it cut.
func TestRedact_AWSRuleDoesNotMatchTheMarker(t *testing.T) {
	text := "see [REDACTED:aws_secret_key]" + strings.Repeat("QmFy", 40)
	if out := Redact(text, Scan(text)); out != text {
		t.Errorf("a redacted text changed again:\n%s", out)
	}
	key := "abcdefghij" + "KLMNOPQRST" + "uvwxyz0123" + "456789ABCD"
	text = "[REDACTED:aws_secret_key] aws_secret=" + key
	if out := Redact(text, Scan(text)); strings.Contains(out, key) {
		t.Errorf("a key right after a marker survives: %s", out)
	}
}
