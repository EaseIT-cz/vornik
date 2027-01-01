package repotest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunWorkflowPreviewSuite is the contract of the previews' record on both
// drivers (GitHub #992): the limits hold where the rows are, also when two
// starts race.
func RunWorkflowPreviewSuite(t *testing.T, repo persistence.WorkflowPreviewRepository) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	row := func(ns string, at time.Time) persistence.WorkflowPreview {
		id := uniqueID("preview")
		return persistence.WorkflowPreview{ID: id, RequestID: "apr_" + id, RenderedSHA256: "sha", Namespace: ns,
			ProjectID: ns + "--finance", WorkflowID: ns + "--finance--spend", DeviceID: "dev_1", StartedAt: at}
	}
	start := func(t *testing.T, p persistence.WorkflowPreview, want error) {
		t.Helper()
		if err := repo.Start(ctx, p, 2); !errors.Is(err, want) {
			t.Fatalf("Start = %v, want %v", err, want)
		}
		if _, err := repo.GetByRequest(ctx, p.RequestID); want != nil && want != persistence.ErrWorkflowPreviewExists && !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("a refused start left a row: %v", err)
		}
	}
	finish := func(t *testing.T, id, state string) {
		t.Helper()
		if err := repo.Finish(ctx, id, state, 0.25, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("one per request, and what is stored", func(t *testing.T) {
		p := row(uniqueID("ns"), now)
		start(t, p, nil)
		again := p
		again.ID = uniqueID("preview")
		start(t, again, persistence.ErrWorkflowPreviewExists)
		finish(t, p.ID, persistence.WorkflowPreviewCompleted)
		finish(t, p.ID, persistence.WorkflowPreviewFailed) // a finished one stays
		start(t, again, persistence.ErrWorkflowPreviewExists)
		got, err := repo.GetByRequest(ctx, p.RequestID)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != p.ID || got.State != persistence.WorkflowPreviewCompleted || got.CostUSD != 0.25 || got.DeviceID != "dev_1" ||
			got.RenderedSHA256 != "sha" || !got.StartedAt.Equal(now) || got.FinishedAt == nil || !got.FinishedAt.Equal(now.Add(time.Minute)) {
			t.Fatalf("stored: %+v", got)
		}
		if byID, err := repo.Get(ctx, p.ID); err != nil || byID.RequestID != p.RequestID {
			t.Fatalf("Get by ID: %+v %v", byID, err)
		}
		if _, err := repo.Get(ctx, again.ID); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("Get of a refused start: %v", err)
		}
	})
	t.Run("one at a time in a namespace, until it is stale", func(t *testing.T) {
		ns := uniqueID("ns")
		start(t, row(ns, now), nil)
		start(t, row(ns, now.Add(time.Minute)), persistence.ErrWorkflowPreviewRunning)
		start(t, row(uniqueID("ns"), now), nil) // another namespace
		start(t, row(ns, now.Add(persistence.WorkflowPreviewStale+time.Second)), nil)
	})
	t.Run("the daily limit counts starts, however they ended", func(t *testing.T) {
		ns := uniqueID("ns")
		for _, state := range []string{persistence.WorkflowPreviewFailed, persistence.WorkflowPreviewStopped} {
			p := row(ns, now)
			start(t, p, nil)
			finish(t, p.ID, state)
		}
		start(t, row(ns, now.Add(23*time.Hour)), persistence.ErrWorkflowPreviewLimit)
		start(t, row(ns, now.Add(24*time.Hour+time.Second)), nil)
	})
	t.Run("two starts at once", func(t *testing.T) {
		ns := uniqueID("ns")
		errs := make([]error, 4)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = repo.Start(ctx, row(ns, now), 9) })
		}
		wg.Wait()
		started := 0
		for _, err := range errs {
			if err == nil {
				started++
			}
		}
		if started != 1 {
			t.Fatalf("%d previews started at once: %v", started, errs)
		}
	})
}
