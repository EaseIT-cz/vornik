package llmspend

import (
	"context"
	"errors"
	"sync"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/pgoutage"
)

// maxWaiting is how many rows may wait for the database at once. Each holds a
// row and a goroutine, a few kilobytes. More are counted as lost.
const maxWaiting = 1000

// longestWait is how long a row waits. Nothing waits for it, and a row that is
// lost lets work past a limit for the rest of the month (GitHub #1501).
const longestWait = time.Hour

// One try may take oneTry, so that a database that does not answer frees the
// place. The try that is made when the daemon stops may take lastTry.
const (
	oneTry  = 10 * time.Second
	lastTry = 2 * time.Second
)

// waiting holds the rows of this process that wait for a PostgreSQL that
// restarts (design, amendment 2026-12-25, GitHub #1413). Recorders are values
// made in many places, and one Drain must reach the rows of all.
var waiting = newBacklog(maxWaiting)

type backlog struct {
	max  int
	mu   sync.Mutex
	n    int
	lost int             // since the last Drain began
	wait context.Context // ends when the daemon stops
	stop context.CancelFunc
}

func newBacklog(limit int) *backlog {
	b := &backlog{max: limit}
	b.wait, b.stop = context.WithCancel(context.Background())
	return b
}

// add takes a place, if there is one.
func (b *backlog) add() (wait context.Context, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.n >= b.max {
		return nil, false
	}
	b.n++
	return b.wait, true
}

func (b *backlog) done(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.n--
	if err != nil {
		b.lost++
	}
}

// Drain is for a daemon that stops: each waiting row is tried once more. It
// returns how many could not be written; each is logged and counted too, except
// those still being tried when ctx ends.
func Drain(ctx context.Context) (lost int) { return waiting.drain(ctx) }

func (b *backlog) drain(ctx context.Context) int {
	b.mu.Lock()
	b.stop()
	b.lost = 0
	b.wait, b.stop = context.WithCancel(context.Background())
	b.mu.Unlock()
	for {
		b.mu.Lock()
		n, lost := b.n, b.lost
		b.mu.Unlock()
		if n == 0 || ctx.Err() != nil {
			return n + lost
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// recordLater writes a row when the database is back, without its caller: a
// chat turn or a search does not wait for its bookkeeping. err is what the first
// try said.
func (r Recorder) recordLater(b *backlog, row *persistence.TaskLLMUsage, err error, write func(context.Context, *persistence.TaskLLMUsage) error) {
	wait, ok := b.add()
	if !ok {
		r.recorded(row, err)
		return
	}
	record := func(limit time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		return write(ctx, row)
	}
	go func() {
		first := true
		err := pgoutage.InsertFor(wait, longestWait, nil, func() error {
			if first {
				first = false
				return err
			}
			return record(oneTry)
		})
		if wait.Err() != nil && pgoutage.ConnectionLost(err) {
			if err = record(lastTry); errors.Is(err, persistence.ErrDuplicateKey) {
				err = nil // an earlier try had written it
			}
		}
		r.recorded(row, err)
		b.done(err)
	}()
}
