package secrets

import (
	"bytes"
	"strings"
	"testing"
)

// Found at: production, 2026-12-26. A second scan-history after --apply found the
// AWS rule again in four rows: the rule matched the words of its own marker,
// "aws_secret_key]", with the 40 characters after it. Each pass over a stored text
// took 40 more characters of an encoded picture and nested another marker.
func TestScan_AWSRuleDoesNotMatchItsOwnMarker(t *testing.T) {
	d, err := NewMultiDetector(Config{Patterns: DefaultPatterns()})
	if err != nil {
		t.Fatal(err)
	}
	pass := func(in []byte) []byte { return Redact(in, d.Scan(in)) }

	blob := strings.Repeat("Zm9v", 10) + "aWSx1sKq" + strings.Repeat("QmFy", 25) // a chance match in base64, shorter than #1498 leaves alone
	once := pass([]byte(blob))
	if !bytes.Contains(once, []byte("[REDACTED:aws_secret_key]")) {
		t.Fatal("the fixture does not match the rule")
	}
	if twice := pass(once); !bytes.Equal(twice, once) {
		t.Errorf("a second pass changed the text:\n%s\n%s", once, twice)
	}

	key := "abcdefghij" + "KLMNOPQRST" + "uvwxyz0123" + "456789ABCD"
	for _, label := range []string{"aws_secret=", "AWS_SECRET_ACCESS_KEY=", `"aws_secret_key":"`} {
		in := []byte("[REDACTED:aws_secret_key] " + label + key)
		if out := pass(in); bytes.Contains(out, []byte(key)) {
			t.Errorf("a key right after a marker survives: %s", out)
		}
	}
}
