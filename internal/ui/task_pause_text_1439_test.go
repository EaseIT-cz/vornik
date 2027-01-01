package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1439: a task that was paused between two attempts looks like any
// paused task, but no run of it waits. Its page says what a resume will do.
func TestTaskPage1439_SaysThatAPausedTaskStartsOver(t *testing.T) {
	const line = "Paused after a failed attempt. It is not tried again until you resume it; it then starts at its first step."
	for name, c := range map[string]struct {
		task persistence.TaskStatus
		run  persistence.ExecutionStatus
		want bool
	}{
		"paused after a failure": {persistence.TaskStatusPaused, persistence.ExecutionStatusFailed, true},
		"paused in its work":     {persistence.TaskStatusPaused, persistence.ExecutionStatusPaused, false},
		"failed":                 {persistence.TaskStatusFailed, persistence.ExecutionStatusFailed, false},
	} {
		t.Run(name, func(t *testing.T) {
			chain := newUIChain466(t, true)
			ctx, now := context.Background(), time.Now().UTC()
			require.NoError(t, chain.srv.taskRepo.Create(ctx, &persistence.Task{ID: "t1439", ProjectID: "alpha", Status: c.task,
				Attempt: 2, MaxAttempts: 3, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
			require.NoError(t, chain.srv.execRepo.Create(ctx, &persistence.Execution{ID: "e1439", TaskID: "t1439", ProjectID: "alpha", Status: c.run}))
			req := httptest.NewRequest(http.MethodGet, "/ui/tasks/t1439", nil)
			req.Header.Set("Authorization", "Bearer "+chain.projectKey)
			rec := httptest.NewRecorder()
			chain.handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code)
			if c.want {
				require.Contains(t, rec.Body.String(), line)
			} else {
				require.NotContains(t, rec.Body.String(), `id="task-pause"`)
			}
		})
	}
}

// The line is a sentence, so on a phone it wraps inside the page and does not
// hide behind the edge (headless Chromium at 390 px, as the #1089 check does).
func TestTaskPage1439_ThePauseLineFitsAPhone(t *testing.T) {
	chrome := findHeadlessChrome(t)
	chain := newUIChain466(t, true)
	ctx, now := context.Background(), time.Now().UTC()
	require.NoError(t, chain.srv.taskRepo.Create(ctx, &persistence.Task{ID: "t1439", ProjectID: "alpha", Status: persistence.TaskStatusPaused,
		Attempt: 2, MaxAttempts: 3, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, chain.srv.execRepo.Create(ctx, &persistence.Execution{ID: "e1439", TaskID: "t1439", ProjectID: "alpha", Status: persistence.ExecutionStatusFailed}))
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+chain.projectKey)
		chain.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	require.NoError(t, page.b.call(page.session, "Emulation.setDeviceMetricsOverride",
		map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}, nil))
	page.navigate(t, ts.URL+"/ui/tasks/t1439")
	var line struct{ VW, SW, Left, Right, Height float64 }
	page.evalJSON(t, `(() => { const r = document.getElementById('task-pause').getBoundingClientRect();
		return JSON.stringify({VW: innerWidth, SW: document.documentElement.scrollWidth, Left: r.left, Right: r.right, Height: r.height}); })()`, &line)
	t.Logf("%+v", line)
	require.Equal(t, 390.0, line.VW)
	require.LessOrEqual(t, line.SW, line.VW+1, "the page is wider than the phone")
	require.GreaterOrEqual(t, line.Left, 0.0)
	require.LessOrEqual(t, line.Right, line.VW)
	require.Greater(t, line.Height, 0.0, "the line is hidden")
}
