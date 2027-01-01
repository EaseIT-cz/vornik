package telegram

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// GitHub #1546: a node died between a task's end and its message. The other
// node had led Telegram for long, had looked for missed ends once at its own
// start, and so the chat was never told.

type gate1546 struct{ leads atomic.Bool }

func (g *gate1546) IsLeader() bool { return g.leads.Load() }

// stuckWatchers cannot remove a row, as while the database is away.
type stuckWatchers struct{ *memWatcherRepo }

func (stuckWatchers) RemoveWatchers(context.Context, string) error { return errors.New("away") }

func TestMissedEnds1546_TheLeaderTellsWhatADeadNodeDidNot(t *testing.T) {
	now := time.Now()
	tasks := map[string]*persistence.Task{
		"task_of_dead_node": {ID: "task_of_dead_node", ProjectID: "p1", Status: persistence.TaskStatusCompleted, UpdatedAt: now.Add(-missedEndQuiet - time.Second)},
		"task_on_its_way":   {ID: "task_on_its_way", ProjectID: "p1", Status: persistence.TaskStatusCompleted, UpdatedAt: now.Add(-time.Second)},
	}
	store := newMemWatcherRepo()
	bot := func(leads bool, watchers persistence.TaskWatcherRepository) *[]apiCall {
		b, calls, stop := makeAutopilotBot(t)
		g := &gate1546{}
		g.leads.Store(leads)
		b.leaderGate, b.watcherRepo = g, watchers
		b.verbosity[111] = "full" // names the whole task id
		b.taskRepo = &mocks.MockTaskRepository{
			GetFunc:  func(_ context.Context, id string) (*persistence.Task, error) { return tasks[id], nil },
			ListFunc: func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil },
		}
		ctx, cancel := context.WithCancel(context.Background())
		b.wg.Add(1)
		// Both started long before the end.
		go b.watchMissedEnds(ctx, now.Add(-time.Hour), 10*time.Millisecond)
		t.Cleanup(func() { cancel(); b.wg.Wait(); stop() })
		time.Sleep(50 * time.Millisecond)
		for id := range tasks { // the ends, after the look at the start
			_ = store.Watch(context.Background(), id, 111)
		}
		time.Sleep(300 * time.Millisecond)
		cancel()
		b.wg.Wait()
		return calls
	}
	about := func(calls *[]apiCall, id string) (n int) {
		for _, c := range *calls {
			if strings.Contains(c.Body, id) {
				n++
			}
		}
		return n
	}

	if calls := bot(false, store); len(*calls) != 0 {
		t.Errorf("a node that does not lead sent %d messages", len(*calls))
	}
	// The row stays, and the leader looks some twenty times more.
	calls := bot(true, stuckWatchers{store})
	if n := about(calls, "of_dead_node"); n != 1 {
		t.Errorf("told %d times, want once", n)
	}
	if n := about(calls, "on_its_way"); n != 0 {
		t.Errorf("an end of a second ago was told %d times; its own notice is on the way", n)
	}
	// A second leader takes the row off the list.
	bot(true, store)
	left, _ := store.WatchedTasks(context.Background())
	if want := []string{"task_on_its_way"}; !slices.Equal(left, want) {
		t.Errorf("still watched: %v, want %v", left, want)
	}
}

// A chat that blocked the bot is tried once.
func TestMissedEnds1546_AnUnreachableChatIsTriedOnce(t *testing.T) {
	b, _, stop := makeAutopilotBot(t)
	defer stop()
	var tries atomic.Int32
	blocked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tries.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`))
	}))
	defer blocked.Close()
	b.httpClient = &http.Client{Transport: &rewritingTransport{base: http.DefaultTransport, targetHost: blocked.URL}}
	b.watcherRepo = stuckWatchers{newMemWatcherRepo()}
	_ = b.watcherRepo.Watch(context.Background(), "task_x", 111)
	b.taskRepo = &mocks.MockTaskRepository{
		GetFunc: func(context.Context, string) (*persistence.Task, error) {
			return &persistence.Task{ID: "task_x", ProjectID: "p1", Status: persistence.TaskStatusCompleted, UpdatedAt: time.Now().Add(-time.Hour)}, nil
		},
		ListFunc: func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil },
	}
	told := map[string]bool{}
	for range 3 {
		b.tellMissedEnds(context.Background(), time.Now(), told)
	}
	if n := tries.Load(); n != 1 {
		t.Errorf("%d attempts, want one", n)
	}
}
