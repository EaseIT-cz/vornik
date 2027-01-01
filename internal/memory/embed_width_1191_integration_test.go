//go:build integration

package memory_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/memory"
)

// widthServer answers /embeddings with vectors of one width and counts calls.
func widthServer(t *testing.T, width int) (string, *atomic.Int64) {
	t.Helper()
	calls := &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		out := struct {
			Data []item `json:"data"`
		}{}
		for i := range req.Input {
			v := make([]float32, width)
			v[i%width] = 1
			out.Data = append(out.Data, item{Index: i, Embedding: v})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1", calls
}

// startWithQueuedChunk starts the real memory manager on the integration
// database with one chunk queued, and returns the chunk's id and the log.
func startWithQueuedChunk(t *testing.T, f *docFixture, cfg memory.Config, wait func(chunkID string) bool) (string, string) {
	t.Helper()
	art := f.artifact("w1191", "INPUT", "upload", 0)
	f.chunks(art, "docs/w1191.md", docScope, "spec", "", 1)
	chunkID := art + "-c0"
	t.Cleanup(func() {
		_, _ = f.db.Exec(`DELETE FROM memory_embed_dlq WHERE chunk_id = $1`, chunkID)
		_, _ = f.db.Exec(`DELETE FROM memory_embed_queue WHERE chunk_id = $1`, chunkID)
	})
	// Oldest in the queue, so another test's leftovers cannot hold it back.
	if _, err := f.db.Exec(`INSERT INTO memory_embed_queue (chunk_id, project_id, enqueued_at) VALUES ($1, $2, now() - interval '10 years')`,
		chunkID, f.project); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	mgr, err := memory.New(cfg, f.db, zerolog.New(zerolog.SyncWriter(&log)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	mgr.Start(ctx)
	deadline := time.Now().Add(15 * time.Second)
	for !wait(chunkID) && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	cancel()
	mgr.Stop()
	return chunkID, log.String()
}

func count1191(t *testing.T, f *docFixture, q, id string) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(q, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// GitHub #1191 (production, 2026-12-20): a 4096-dimension model was saved
// against the vector(1024) column. Every note was sent to the provider, paid
// for, refused by the database and dead-lettered, while the instance looked
// healthy. The width is now checked when memory starts: nothing is sent, the
// note waits in the queue, and the log names the model and both widths.
func TestIntegration_EmbedWidth1191_RefusedAtStart(t *testing.T) {
	f := newDocFixture(t)
	url, calls := widthServer(t, 4096)
	start := time.Now()
	id, log := startWithQueuedChunk(t, f, memory.Config{
		EmbeddingEndpoint: url, EmbeddingModel: "wide-model", EmbeddingDimension: 4096, WorkerConcurrency: 1,
	}, func(id string) bool {
		// Until the note is dead-lettered (the bug), or two worker ticks.
		return count1191(t, f, `SELECT count(*) FROM memory_embed_dlq WHERE chunk_id = $1`, id) > 0 || time.Since(start) > 11*time.Second
	})
	if n := count1191(t, f, `SELECT count(*) FROM memory_embed_dlq WHERE chunk_id = $1`, id); n != 0 {
		var reason, last string
		_ = f.db.QueryRow(`SELECT reason, last_error FROM memory_embed_dlq WHERE chunk_id = $1`, id).Scan(&reason, &last)
		t.Errorf("the note was dead-lettered: %s: %s", reason, last)
	}
	if n := count1191(t, f, `SELECT count(*) FROM memory_embed_queue WHERE chunk_id = $1`, id); n != 1 {
		t.Errorf("queue rows = %d, want 1: the note waits for a model that fits", n)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("provider calls = %d, want 0", n)
	}
	for _, want := range []string{`"level":"error"`, "wide-model", "4096", "1024"} {
		if !strings.Contains(log, want) {
			t.Errorf("log does not contain %q:\n%s", want, log)
		}
	}
}

// With memory.embedding_dimension unset the code default was 1536, which no
// shipped column stores: a 1024-dimension model had every note parked as a
// mismatch. Unset now means the column's width.
func TestIntegration_EmbedWidth1191_UnsetTakesTheColumnWidth(t *testing.T) {
	f := newDocFixture(t)
	url, _ := widthServer(t, 1024)
	const embedded = `SELECT count(*) FROM project_memory_chunks WHERE id = $1 AND embedding IS NOT NULL`
	const dead = `SELECT count(*) FROM memory_embed_dlq WHERE chunk_id = $1`
	id, log := startWithQueuedChunk(t, f, memory.Config{
		EmbeddingEndpoint: url, EmbeddingModel: "fits", WorkerConcurrency: 1,
	}, func(id string) bool { return count1191(t, f, embedded, id)+count1191(t, f, dead, id) > 0 })
	if count1191(t, f, embedded, id) != 1 {
		t.Fatalf("the note was not embedded:\n%s", log)
	}
}

func TestIntegration_EmbedWidth1191_ReadsTheColumn(t *testing.T) {
	f := newDocFixture(t)
	if w, err := memory.EmbeddingColumnWidth(context.Background(), f.db); err != nil || w != 1024 {
		t.Fatalf("EmbeddingColumnWidth = %d, %v; want 1024", w, err)
	}
}

// The projects a model change leaves with the old model's vectors: a project
// whose notes have none is not named.
func TestIntegration_EmbedWidth1191_ProjectsWithVectors(t *testing.T) {
	f := newDocFixture(t)
	url, _ := widthServer(t, 1024)
	has := func() bool {
		projects, err := memory.ProjectsWithVectors(context.Background(), f.db)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(projects, f.project)
	}
	const embedded = `SELECT count(*) FROM project_memory_chunks WHERE id = $1 AND embedding IS NOT NULL`
	before := true
	startWithQueuedChunk(t, f, memory.Config{EmbeddingEndpoint: url, EmbeddingModel: "fits", WorkerConcurrency: 1}, func(id string) bool {
		if count1191(t, f, embedded, id) == 0 {
			before = has()
			return false
		}
		return true
	})
	if before {
		t.Error("the project was named before it had a vector")
	}
	if !has() {
		t.Error("the project with a vector is not named")
	}
}
