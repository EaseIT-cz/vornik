package service

import (
	"context"
	"net"
	"syscall"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/storage"
)

// onceAway loses the connection of its first Record.
type onceAway struct{ events []string }

func (r *onceAway) Upsert(context.Context, *persistence.TaskLLMUsage) error { return nil }

func (r *onceAway) Record(context.Context, *persistence.TaskLLMUsage) error {
	if len(r.events) == 0 {
		r.events = append(r.events, "lost")
		return &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	r.events = append(r.events, "recorded")
	return nil
}

// GitHub #1413: the cost of a model call waits for a database that restarts. A
// daemon that stops meanwhile writes it before it closes the database.
func TestShutdown_1413_WaitingSpendIsWrittenBeforeTheDatabaseCloses(t *testing.T) {
	t.Setenv("VORNIK_DRAIN_GRACE_SECONDS", "0")
	repo := &onceAway{}
	c := &Container{Logger: zerolog.Nop(), backend: &storage.Backend{Close: func() error {
		repo.events = append(repo.events, "closed")
		return nil
	}}}
	llmspend.New(repo, nil, "s", "r").Record(context.Background(), llmspend.Input{ProjectID: "p", Model: "m", PromptTokens: 1})
	_ = c.shutdown()
	if len(repo.events) != 3 || repo.events[1] != "recorded" || repo.events[2] != "closed" {
		t.Errorf("got %v, want lost, recorded, closed", repo.events)
	}
}
