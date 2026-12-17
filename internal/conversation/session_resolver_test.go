package conversation

import (
	"context"
	"testing"
)

type byName1119 struct{ ch Channel }

func (r byName1119) ResolveChannel(string) Channel { return r.ch }

type bySession1119 struct {
	byName1119
	owner Channel
}

func (r bySession1119) ResolveChannelForSession(string, string) Channel { return r.owner }

// GitHub #1119: ResolveForSession prefers the session's owner, and a resolver
// that cannot tell keeps resolving by name.
func TestResolveForSession1119(t *testing.T) {
	first, owner := &fakeNamedChannel1119{"a"}, &fakeNamedChannel1119{"b"}
	if got := ResolveForSession(bySession1119{byName1119{first}, owner}, "slack", "T/D#main"); got != owner {
		t.Fatalf("session-aware resolver: got %v, want the owner", got)
	}
	if got := ResolveForSession(bySession1119{byName1119{first}, nil}, "slack", "T/D#main"); got != nil {
		t.Fatalf("no owner: got %v, want nil (never the by-name channel)", got)
	}
	if got := ResolveForSession(byName1119{first}, "slack", "T/D#main"); got != first {
		t.Fatalf("by-name resolver: got %v, want its channel", got)
	}
}

type fakeNamedChannel1119 struct{ name string }

func (f *fakeNamedChannel1119) Name() string                          { return f.name }
func (f *fakeNamedChannel1119) Start(context.Context, Receiver) error { return nil }
func (f *fakeNamedChannel1119) Stop() error                           { return nil }
func (f *fakeNamedChannel1119) Send(context.Context, ChannelMessage) (string, error) {
	return "", nil
}
func (f *fakeNamedChannel1119) ListSessions(context.Context) ([]Session, error) { return nil, nil }
func (f *fakeNamedChannel1119) ResolveSpeaker(context.Context, string) (Speaker, error) {
	return Speaker{}, nil
}
