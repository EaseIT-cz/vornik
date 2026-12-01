package memory

// #940: with no embedder configured, the worker dequeued every new chunk,
// failed to embed it (not_configured) and moved it to memory_embed_dlq, to
// be retried indefinitely (clean VM, 2026-11-28: five notes, five DLQ rows,
// a warning per batch). Keyword-only memory leaves chunks queued and
// unembedded instead; they stay keyword-searchable and drain once an
// embedder is configured.
// Design: installation-onboarding-guide-design.md, Amendment 2026-11-28 (#940).

import (
	"bytes"
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestWorker940_NoEmbedderLeavesChunksQueued(t *testing.T) {
	cfg := Config{} // no endpoint, no model: keyword-only
	r, mock, cleanup := newRepo(t)
	defer cleanup()
	var logs bytes.Buffer
	w := NewWorker(cfg, r, NewEmbedder(cfg), zerolog.New(&logs))
	w.setMetrics(freshMetrics())
	// The DLQ replay still runs, so a chunk dead-lettered before this change
	// goes back to the queue, where it waits for an embedder too.
	mock.ExpectQuery("FROM memory_embed_dlq").
		WillReturnRows(sqlmock.NewRows([]string{
			"chunk_id", "project_id", "reason", "last_error",
			"retry_count", "retry_after", "first_failed_at", "last_failed_at",
		}))
	w.processBatch(context.Background())
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if logs.Len() != 0 {
		t.Errorf("an unconfigured embedder made the worker log per batch:\n%s", logs.String())
	}
}
