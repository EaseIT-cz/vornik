package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

// ledger1757 is one key's spend and tasks: what the usage ledger and the task
// table answer for it.
type ledger1757 struct {
	persistence.TaskLLMUsageRepository
	mu       sync.Mutex
	spent    float64
	countErr error
	tasks    []*persistence.Task
}

func (l *ledger1757) SumCostByAPIKey(context.Context, string, time.Time, time.Time) (float64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.spent, nil
}

func (l *ledger1757) repo() *mocks.MockTaskRepository {
	return &mocks.MockTaskRepository{
		CreateFunc: func(_ context.Context, t *persistence.Task) error {
			time.Sleep(time.Millisecond) // widens the gap between the count and the insert
			l.mu.Lock()
			defer l.mu.Unlock()
			l.tasks = append(l.tasks, t)
			return nil
		},
		CountFunc: func(_ context.Context, f persistence.TaskFilter) (int64, error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			var n int64
			for _, t := range l.tasks {
				for _, st := range f.Statuses {
					if t.Status == st && f.CreatedByAPIKeyID != nil && *f.CreatedByAPIKeyID == "k1" {
						n++
					}
				}
			}
			return n, l.countErr
		},
		GetByIdempotencyKeyFunc: func(_ context.Context, _, key string) (*persistence.Task, error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			for _, t := range l.tasks {
				if t.IdempotencyKey != nil && *t.IdempotencyKey == key {
					return t, nil
				}
			}
			return nil, persistence.ErrNotFound
		},
	}
}

func (l *ledger1757) end(cost float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tasks[len(l.tasks)-1].Status = persistence.TaskStatusCompleted
	l.spent += cost
}

func server1757(l *ledger1757, estimate float64) *Server {
	s := NewServer(WithLLMUsageRepository(l), WithTaskRepository(l.repo()))
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"p1": {ID: "p1", Budget: registry.ProjectBudget{ReservationEstimateUSD: estimate}}})
	s.projectRegistry = reg
	return s
}

func postTask1757(s *Server, capUSD *float64, idem string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/tasks", strings.NewReader(`{"taskType":"research","idempotencyKey":"`+idem+`"}`))
	req = req.WithContext(context.WithValue(req.Context(), identityKey, &auth.Identity{BoundProjectID: "p1",
		Extra: map[string]any{auth.ExtraDBKeyRow: &persistence.APIKey{ID: "k1", ProjectID: "p1", BudgetCapUSD: capUSD}}}))
	rec := httptest.NewRecorder()
	s.CreateTask(rec, req)
	return rec
}

// GitHub #1757 (security audit #1697): the cap was compared only with the money
// already recorded, so a key could start work far over it before its first
// task reported a cost.
func TestKeyCapCountsOpenTasks_1757(t *testing.T) {
	ten := 10.0
	l := &ledger1757{spent: 9}
	s := server1757(l, 2)

	require.Equal(t, http.StatusAccepted, postTask1757(s, &ten, "a").Code, "under the cap with nothing open")
	rec := postTask1757(s, &ten, "b")
	require.Equal(t, http.StatusPaymentRequired, rec.Code, "9 spent and 2 held for the open task")
	assert.Contains(t, rec.Body.String(), "1 open tasks")
	assert.Less(t, postTask1757(s, &ten, "a").Code, 300, "a repeat of the request that made the open task starts nothing")

	l.end(0.5)
	assert.Equal(t, http.StatusAccepted, postTask1757(s, &ten, "b").Code, "9.5 spent and nothing open")
	assert.Equal(t, http.StatusAccepted, postTask1757(s, nil, "c").Code, "a key without a cap")
	assert.Equal(t, http.StatusAccepted, postTask1757(s, nil, "d").Code, "a key without a cap")

	l.countErr = errors.New("db down")
	assert.Equal(t, http.StatusAccepted, postTask1757(s, &ten, "e").Code, "as for an unreadable spend, the project's limits decide")
}

// The finding's own case: many calls at once, before any task has a cost.
func TestKeyCapHoldsForCallsAtOnce_1757(t *testing.T) {
	five := 5.0
	l := &ledger1757{}
	s := server1757(l, 0) // no figure of its own: the default, 1 dollar a task
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() { defer wg.Done(); postTask1757(s, &five, "") }()
	}
	wg.Wait()
	assert.Len(t, l.tasks, 5)
}

// The other ways a key starts a task use the same gate.
func TestKeyCapCountsOpenTasks_A2AAndDelegate_1757(t *testing.T) {
	ten := 10.0
	key := &persistence.APIKey{ID: "k1", ProjectID: "p1", BudgetCapUSD: &ten}
	l := &ledger1757{spent: 9, tasks: []*persistence.Task{{ID: "t", Status: persistence.TaskStatusRunning}}}
	s := server1757(l, 2)
	ctx := context.Background()

	_, err := s.checkCompanionKeyBudget(ctx, key, "p1", "")
	require.ErrorContains(t, err, "BUDGET_EXCEEDED")
	rec := httptest.NewRecorder()
	release, ok := s.a2aSubmitAllowed(rec, httptest.NewRequest(http.MethodPost, "/", nil), key, "p1", "wf")
	release()
	require.False(t, ok)
	require.Equal(t, http.StatusPaymentRequired, rec.Code)

	l.end(0.5)
	release, err = s.checkCompanionKeyBudget(ctx, key, "p1", "")
	require.NoError(t, err)
	release()
	release, ok = s.a2aSubmitAllowed(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), key, "p1", "wf")
	release()
	require.True(t, ok)

	// An unreadable count refuses an A2A submit, as an unreadable spend does.
	l.countErr = errors.New("db down")
	rec = httptest.NewRecorder()
	release, ok = s.a2aSubmitAllowed(rec, httptest.NewRequest(http.MethodPost, "/", nil), key, "p1", "wf")
	release()
	require.False(t, ok)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
}
