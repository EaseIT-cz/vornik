package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1736: console inbox must escape bidi/zero-width in ArgsPretty
// while ArgsSHA256 and ArgsJSON stay as stored.
func TestNewBrokerActionCardEscapesBidiAndZeroWidth(t *testing.T) {
	now := time.Now().UTC()
	row := &persistence.BrokerAction{
		ActionID: "ba_1736", ProjectID: "proj-1", WorkflowID: "wf", ActionKind: "write", Tool: "mcp__x__write",
		ArgsJSON:   []byte(`{"note":"a` + "\u202e" + `b` + "\u200b" + `c café naïve ✓🚀"}`),
		ArgsSHA256: "deadbeef", Status: persistence.ApprovalPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	srv := &Server{}
	card := srv.newBrokerActionCard(context.Background(), row)
	for _, want := range []string{`\u202e`, `\u200b`, `café`, `naïve`, `✓🚀`} {
		if !strings.Contains(card.ArgsPretty, want) {
			t.Errorf("ArgsPretty lacks %q:\n%s", want, card.ArgsPretty)
		}
	}
	if strings.Contains(card.ArgsPretty, "\u202e") || strings.Contains(card.ArgsPretty, "\u200b") {
		t.Errorf("ArgsPretty shows raw invisible runes:\n%s", card.ArgsPretty)
	}
	if card.ArgsSHA256 != "deadbeef" {
		t.Errorf("ArgsSHA256 changed: %s", card.ArgsSHA256)
	}
	if !strings.Contains(string(row.ArgsJSON), "\u202e") {
		t.Errorf("ArgsJSON mutated: %s", row.ArgsJSON)
	}
}
