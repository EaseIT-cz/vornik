package registry

// GitHub #1126 (broker design, amendment 2026-12-15): a broker egress may
// declare expects_reply; it defaults to false.

import (
	"strings"
	"testing"
)

func TestBrokerEgress1126_ExpectsReplyParses(t *testing.T) {
	b := parseBroker(t, validBrokerYAML)
	if b.Egress.ExpectsReply {
		t.Fatal("expects_reply defaults to false")
	}
	withFlag := strings1126(validBrokerYAML)
	if withFlag == validBrokerYAML {
		t.Fatal("the fixture's egress block changed: strings1126 added nothing (review 9b5f #3)")
	}
	b = parseBroker(t, withFlag)
	if err := b.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if !b.Egress.ExpectsReply {
		t.Fatal("expects_reply: true was not parsed")
	}
}

// strings1126 adds expects_reply: true to the fixture's egress block.
func strings1126(y string) string {
	return strings.Replace(y, "egress:\n  output: digest.json\n", "egress:\n  output: digest.json\n  expects_reply: true\n", 1)
}
