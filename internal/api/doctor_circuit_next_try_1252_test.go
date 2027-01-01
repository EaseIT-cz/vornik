package api

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1252: after a usage limit a circuit stays open for minutes to an
// hour, so both doctor checks say when it next lets a call through.
func TestDoctorCircuits1252_TheOpenLineSaysWhenItTriesAgain(t *testing.T) {
	at := time.Date(2026, 12, 23, 23, 9, 0, 0, time.UTC)
	snaps := func() []chat.ModelHealthSnapshot {
		return []chat.ModelHealthSnapshot{{Route: "agent", Model: "m1", State: "open", OpenSince: at, RetryAt: at.Add(time.Hour)}}
	}
	h := &DoctorHandlers{modelCircuits: snaps, agentCircuits: snaps}
	for _, c := range []DoctorCheck{h.checkModelCircuits(), h.checkAgentModelCircuits()} {
		if len(c.Items) != 1 || !strings.Contains(c.Items[0], "next try at 2026-12-24T00:09:00Z") {
			t.Errorf("%s: %v", c.Name, c.Items)
		}
	}
}
