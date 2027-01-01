package memory

// GitHub #1633 (found at: production, 2026-12-29). When the caller had gone, a
// hybrid search that failed for that reason went on to the full-text and the
// exact-text search with the same cancelled context, and logged a degraded
// search. Lower because: the live log showed it; the statements sent are what a
// repository test can count.

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestASearchWhoseCallerHasGoneStartsNoFallback_1633(t *testing.T) {
	var none time.Time
	vec := []float32{1}
	for name, search := range map[string]func(context.Context, *Repository, []float32) error{
		"plain": func(ctx context.Context, r *Repository, v []float32) error {
			_, err := r.HybridSearch(ctx, "p", v, "two words", 5)
			return err
		},
		"scoped": func(ctx context.Context, r *Repository, v []float32) error {
			_, err := r.hybridSearchTemporal(ctx, "p", v, "two words", 5, none, none, ScopeFilter{RepoScope: "s"})
			return err
		},
		"epochs": func(ctx context.Context, r *Repository, v []float32) error {
			_, err := r.HybridSearchWithEpochs(ctx, "p", v, "two words", 5, []string{"e"}, true, none, none, "", false)
			return err
		},
	} {
		for arm, v := range map[string][]float32{"hybrid": vec, "full-text": nil} {
			t.Run(name+"/"+arm, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = db.Close() }()
				var logged bytes.Buffer
				r := NewRepository(db)
				r.SetLogger(zerolog.New(&logged))
				r.pgvectorOnce.Do(func() { r.pgvectorAvail = true })
				ctx, cancel := context.WithCancel(context.Background())
				// The caller goes while the first statement runs.
				if arm == "hybrid" {
					expectHybridSettings(mock)
				}
				mock.ExpectQuery("FROM project_memory_chunks").WillDelayFor(10 * time.Second).WillReturnRows(sqlmock.NewRows([]string{"id"}))
				time.AfterFunc(20*time.Millisecond, cancel)
				if err := search(ctx, r, v); err == nil {
					t.Fatal("a search whose caller has gone returned an answer")
				} else if got := err.Error(); bytes.Contains([]byte(got), []byte("tier-3")) {
					t.Errorf("the exact-text search was started for a caller that has gone: %v", err)
				}
				if logged.Len() > 0 {
					t.Errorf("logged a degraded search: %s", logged.String())
				}
			})
		}
	}
}
