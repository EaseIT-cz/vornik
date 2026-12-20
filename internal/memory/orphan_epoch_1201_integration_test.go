//go:build integration

package memory_test

// GitHub #1201 (found at: production, 2026-12-20: a project restored from a
// backup kept its chunks' epoch_id but not the corpus_epochs rows they named,
// so every uploaded document vanished from recall). Lower because: the bug
// was observed as a recall in production, which a test cannot reach; this
// test runs the statements that excluded the chunks (every epoch-aware
// search statement) against the real pgvector database.
//
// The design (rag-ingest-pipeline-design §7) says a chunk that loses its
// epoch stays visible ("loss-of-epoch demotes the chunk"); only a chunk of a
// rolled-back epoch, whose record exists but is no longer active, is hidden.

import (
	"context"
	"sort"
	"testing"
	"time"

	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence"
)

func TestIntegration_OrphanedEpochStaysVisible_1201(t *testing.T) {
	db := openIngestRecallDB(t)
	repo := memory.NewRepository(db)
	ctx := context.Background()
	const marker = "quorvantle"
	f := seedScopedChunks(t, db, marker, nil)
	vec := embedAll(t, db, repo, f)

	active := persistence.GenerateID("epoch")
	rolledBack := persistence.GenerateID("epoch")
	orphan := persistence.GenerateID("epoch") // never inserted: the restore lost it
	for _, id := range []string{active, rolledBack} {
		if _, err := db.Exec(`INSERT INTO corpus_epochs (id, project_id) VALUES ($1, $2)`, id, f.project); err != nil {
			t.Fatal(err)
		}
	}
	// Keys are f.byScope scopes; "" (the epochless chunk) is left unstamped.
	stamp := map[string]string{scopeA: orphan, scopeB: rolledBack, "*": active}
	for scope, epoch := range stamp {
		if _, err := db.Exec(`UPDATE project_memory_chunks SET epoch_id = $1 WHERE id = $2`, epoch, f.byScope[scope]); err != nil {
			t.Fatal(err)
		}
	}
	activeSet := []string{active}
	want := f.want(scopeA, "*", "") // orphaned, active, epochless; not the rolled-back one
	var none time.Time

	paths := map[string]func() ([]string, error){
		"hybrid": func() ([]string, error) {
			return hitIDs1201(repo.HybridSearchWithEpochs(ctx, f.project, vec, marker, 20, activeSet, true, none, none, "", false))
		},
		"keyword": func() ([]string, error) {
			return hitIDs1201(repo.HybridSearchWithEpochs(ctx, f.project, nil, marker, 20, activeSet, true, none, none, "", false))
		},
		"substring": func() ([]string, error) {
			return hitIDs1201(memory.SubstringSearchWithEpochsActiveForTest(ctx, repo, f.project, marker, 20, activeSet))
		},
		"viz sample": func() ([]string, error) {
			got, err := repo.SampleChunksForViz(ctx, f.project, activeSet, false, 20)
			out := make([]string, 0, len(got))
			for _, c := range got {
				out = append(out, c.ID)
			}
			return out, err
		},
	}
	for name, run := range paths {
		got, err := run()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sort.Strings(got)
		if !sameIDs1201(got, want) {
			t.Errorf("%s: got %v, want %v (the orphaned-epoch chunk %s must be visible, the rolled-back %s hidden)",
				name, got, want, f.byScope[scopeA], f.byScope[scopeB])
		}
	}
}

func hitIDs1201(rs []memory.SearchResult, err error) ([]string, error) {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.ChunkID)
	}
	return out, err
}

func sameIDs1201(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
