package datasubject

import (
	"strings"
	"testing"
)

// GitHub #1456: the reports say what they could not attribute, and nothing when
// there is nothing.
func TestUnattributedMessages(t *testing.T) {
	if got := UnattributedMessages(0, 0); got != nil {
		t.Errorf("nothing to say, said %q", got)
	}
	got := strings.Join(UnattributedMessages(16, 3), "\n")
	for _, want := range []string{"16 message(s) that people wrote in tasks of this installation are stored without a known author", "3 message(s)", "an erasure does not change them"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing in %q", want, got)
		}
	}
}
