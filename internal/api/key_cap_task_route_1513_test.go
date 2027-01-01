package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// GitHub #1513: a key over its own spending cap was refused a delegation, but
// POST /projects/{p}/tasks still made its task.
func TestCreateTask1513_TheKeysOwnCapHolds(t *testing.T) {
	capUSD := 1.0
	for name, tc := range map[string]struct {
		usage   spendStub
		cap     *float64
		refused bool
	}{
		"at the cap":              {spendStub{spend: 1}, &capUSD, true},
		"under the cap":           {spendStub{spend: 0.4}, &capUSD, false},
		"no cap":                  {spendStub{spend: 50}, nil, false},
		"the spend is unreadable": {spendStub{err: errors.New("db down")}, &capUSD, false},
	} {
		t.Run(name, func(t *testing.T) {
			created := 0
			srv := NewServer(WithLLMUsageRepository(tc.usage), WithTaskRepository(&mocks.MockTaskRepository{
				CreateFunc: func(context.Context, *persistence.Task) error { created++; return nil },
			}))
			req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/p1/tasks", strings.NewReader(`{"taskType":"research"}`))
			req = req.WithContext(context.WithValue(req.Context(), identityKey, &auth.Identity{
				BoundProjectID: "p1",
				Extra:          map[string]any{auth.ExtraDBKeyRow: &persistence.APIKey{ID: "k1", ProjectID: "p1", BudgetCapUSD: tc.cap}},
			}))
			rec := httptest.NewRecorder()
			srv.CreateTask(rec, req)
			if tc.refused {
				assert.Equal(t, http.StatusPaymentRequired, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), "BUDGET_EXCEEDED")
				assert.Zero(t, created)
				return
			}
			assert.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
			assert.Equal(t, 1, created)
		})
	}
}
