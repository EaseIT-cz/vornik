package retention

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/memory"
)

// GitHub #1430: the record of who allowed a shared chat memory lives as long as
// the memory and a week more (chat memory write design §5.3.4). Nothing deleted
// it before.
func TestChatMemoryAuditOutlivesTheMemory(t *testing.T) {
	want := memory.DefaultClassPolicies[memory.ClassChatMemory].TTL + 7*24*time.Hour
	if got := time.Duration(ChatMemoryAuditDays) * 24 * time.Hour; got != want {
		t.Errorf("the record is kept %v, want the memory's %v", got, want)
	}
}
