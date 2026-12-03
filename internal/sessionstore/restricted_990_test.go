package sessionstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #990 (GDPR design §4.28.2 item 2). Found at review (the design's
// as-built read), observable at integration: a channel session linked to a
// restricted subject went to the dispatcher's model every turn, from the
// row or from the cached copy (a restriction does not change the row's
// version), and a save would overwrite the stored history. Lower because:
// the persister is the only door between the row and the channel.
func TestPersister990_ARestrictedSessionIsWithheld(t *testing.T) {
	ctx := context.Background()
	repo := newFakeRepo()
	p := New(repo, "telegram", zerolog.Nop())
	hist := []chat.Message{{Role: "user", Content: "SECRET about the subject"}}
	if err := p.Save(ctx, "s1", "proj", hist); err != nil {
		t.Fatal(err)
	}
	restricted := false
	var checked string
	p.Restricted = func(_ context.Context, rowID string) (bool, error) { checked = rowID; return restricted, nil }

	got, _, found, err := p.Load(ctx, "s1")
	if err != nil || !found || len(got) != 1 || got[0].Content != "SECRET about the subject" {
		t.Fatalf("unrestricted load = %+v, %v, %v", got, found, err)
	}
	if checked != "telegram/s1" {
		t.Fatalf("checked row id %q, want telegram/s1", checked)
	}

	restricted = true
	if p.Fresh(ctx, "s1") {
		t.Fatal("a restricted session's cached copy is served")
	}
	got, _, _, err = p.Load(ctx, "s1")
	if err != nil || len(got) != 1 || strings.Contains(got[0].Content, "SECRET") || got[0].Content != persistence.WithheldLine(1, "conversation history") {
		t.Fatalf("restricted load = %+v, %v", got, err)
	}
	if err := p.Save(ctx, "s1", "proj", []chat.Message{{Role: "user", Content: "new turn"}}); !errors.Is(err, ErrSessionRestricted) || !errors.Is(err, ErrSessionMoved) {
		t.Fatalf("save over a restricted session = %v, want ErrSessionRestricted (an ErrSessionMoved)", err)
	}
	row, _ := repo.Load(ctx, "telegram", "s1")
	var stored []chat.Message
	_ = json.Unmarshal(row.History, &stored)
	if len(stored) != 1 || stored[0].Content != "SECRET about the subject" {
		t.Fatalf("the stored history changed: %+v", stored)
	}

	// A failed check withholds too.
	p.Restricted = func(context.Context, string) (bool, error) { return false, errors.New("db down") }
	if got, _, _, _ := p.Load(ctx, "s1"); len(got) != 1 || strings.Contains(got[0].Content, "SECRET") {
		t.Fatalf("a failed check served the history: %+v", got)
	}
	if p.Fresh(ctx, "s1") {
		t.Fatal("a failed check served the cached copy")
	}

	restricted = false
	p.Restricted = func(context.Context, string) (bool, error) { return false, nil }
	if got, _, _, _ := p.Load(ctx, "s1"); len(got) != 1 || got[0].Content != "SECRET about the subject" {
		t.Fatalf("after the lift the history returns: %+v", got)
	}
}
