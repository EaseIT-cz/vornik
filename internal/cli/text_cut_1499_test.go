package cli

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// GitHub #1499 (found at review): a line of vornikctl task chat ended inside a character.
func TestTextCut1499_ALineEndsAtACharacter(t *testing.T) {
	for n := 20; n < 24; n++ {
		if got := summariseLine(strings.Repeat("ž", 40), n); got == "" || !utf8.ValidString(got) {
			t.Errorf("cut at %d: %q", n, got)
		}
	}
}
