package chatorigin

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
)

// sessionResolver1119 knows which channel instance owns each session, as the
// container's resolver does for two Slack apps on one team (GitHub #1119).
type sessionResolver1119 struct {
	first   conversation.Channel
	owners  map[string]conversation.Channel
	queried []string
}

func (r *sessionResolver1119) ResolveChannel(string) conversation.Channel { return r.first }
func (r *sessionResolver1119) ResolveChannelForSession(_, sessionID string) conversation.Channel {
	r.queried = append(r.queried, sessionID)
	return r.owners[sessionID]
}

// GitHub #1119: a completion notice for a turn that came from the second
// Slack app's DM resolved "the slack channel", the first app's, and failed
// with channel_not_found. ResolveForTurn must ask for the session's owner.
func TestResolveForTurn1119_AsksForTheSessionsOwner(t *testing.T) {
	first := &fakeChannel{name: "slack"}
	owner := &fakeChannel{name: "slack"}
	r := &sessionResolver1119{first: first, owners: map[string]conversation.Channel{"T1/D_B#main": owner}}
	row := &persistence.ChatAuditEntry{ID: "chat_1", ChatID: "slack:T1/D_B#main"}
	got, ok := ResolveForTurn(context.Background(), "chat_1", fakeAudit{row: row}, r)
	if !ok || got.Channel != owner {
		t.Fatalf("ResolveForTurn = %v, ok %v; want the session's owner, not the first slack channel", got.Channel, ok)
	}
	if len(r.queried) != 1 || r.queried[0] != "T1/D_B#main" {
		t.Fatalf("owner lookups = %v; want one, for the turn's session", r.queried)
	}
}

// Review e212 NB-6: when the resolver finds no owner, the turn's origin is
// unavailable; it is never resolved to the first channel.
func TestResolveForTurn1119_NoOwnerIsUnavailable(t *testing.T) {
	r := &sessionResolver1119{first: &fakeChannel{name: "slack"}, owners: map[string]conversation.Channel{}}
	row := &persistence.ChatAuditEntry{ID: "chat_1", ChatID: "slack:T1/D_NOBODY#main"}
	got, ok := ResolveForTurn(context.Background(), "chat_1", fakeAudit{row: row}, r)
	if ok || got.Channel != nil || got.Reason != ReasonChannelUnavailable {
		t.Fatalf("ResolveForTurn = %+v, ok %v; want not ok, no channel, ReasonChannelUnavailable", got, ok)
	}
}
