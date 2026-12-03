package service

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/storage"
)

// GitHub #990, review 433a F1: the restriction checks are wired whenever the
// repositories exist, and fail closed without a database.
func TestRestrictionWiring990(t *testing.T) {
	db := sqlitetest.Memory(t)
	ctx := context.Background()
	c := &Container{DB: db.DB, repos: &storage.Repositories{
		ChannelSessions:  newFakeChanSessionRepo(),
		OperatorProfiles: sqlite.NewOperatorProfileRepository(db.DB),
	}}
	p := c.channelSessionPersister("webchat")
	if p == nil || p.Restricted == nil {
		t.Fatal("the channel-session persister has no restriction check")
	}
	if r, err := p.Restricted(ctx, "webchat/s1"); err != nil || r {
		t.Fatalf("an unlinked session: %v, %v", r, err)
	}
	sqlitetest.RestrictRow(t, db.DB, "channel_sessions", "webchat/s1", "p")
	if r, err := p.Restricted(ctx, "webchat/s1"); err != nil || !r {
		t.Fatalf("a restricted session: %v, %v", r, err)
	}
	if _, ok := c.dispatcherOperatorProfiles().(*persistence.RestrictedOperatorProfiles); !ok {
		t.Fatal("the dispatcher's profile repository is not the restricting wrap")
	}

	noDB := &Container{repos: &storage.Repositories{ChannelSessions: newFakeChanSessionRepo()}}
	if _, err := noDB.channelSessionPersister("webchat").Restricted(ctx, "webchat/s1"); err == nil {
		t.Fatal("without a database the session check must fail (and so withhold)")
	}
}
