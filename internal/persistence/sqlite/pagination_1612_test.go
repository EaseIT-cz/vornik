package sqlite_test

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// #1612: rows sharing the primary sort key must page in id DESC order
// without repeats or omissions. Each test seeds rows with identical
// sort keys (ascending ids, inserted ascending), then walks two pages.

func assertIDs1612(t *testing.T, name string, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: want %v, got %v", name, want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: want %v, got %v", name, want, got)
		}
	}
}

func TestChatAudit_List_EqualTimestampsOrderByIDWithOffset_1612(t *testing.T) {
	db := newTestDB(t)
	repo := sqlite.NewChatAuditRepository(db.DB)
	ctx := context.Background()
	ts := time.Date(2026, 5, 18, 14, 0, 0, 0, time.UTC)
	for _, id := range []string{"chat-a", "chat-b", "chat-c"} {
		if err := repo.Insert(ctx, &persistence.ChatAuditEntry{ID: id, Timestamp: ts, ChatID: "c1"}); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	// Older row with a larger id: ts must dominate id.
	if err := repo.Insert(ctx, &persistence.ChatAuditEntry{ID: "chat-z", Timestamp: ts.Add(-time.Hour), ChatID: "c1"}); err != nil {
		t.Fatalf("seed chat-z: %v", err)
	}
	ids := func(rows []*persistence.ChatAuditEntry) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ID
		}
		return out
	}
	rows, err := repo.List(ctx, persistence.ChatAuditFilter{PageSize: 2})
	if err != nil {
		t.Fatalf("List page 1: %v", err)
	}
	assertIDs1612(t, "page 1", ids(rows), "chat-c", "chat-b")
	rows, err = repo.List(ctx, persistence.ChatAuditFilter{PageSize: 2, Offset: 2})
	if err != nil {
		t.Fatalf("List page 2: %v", err)
	}
	assertIDs1612(t, "page 2", ids(rows), "chat-a", "chat-z")
}

func TestMemoryRetrievalAudit_List_EqualTimestampsOrderByIDWithOffset_1612(t *testing.T) {
	db := newTestDB(t)
	repo := sqlite.NewMemoryRetrievalAuditRepository(db.DB)
	ctx := context.Background()
	ts := time.Date(2026, 5, 18, 14, 0, 0, 0, time.UTC)
	for _, id := range []string{"retr-a", "retr-b", "retr-c"} {
		if err := repo.Record(ctx, &persistence.MemoryRetrievalAudit{ID: id, ProjectID: "p1", Query: "q", RetrievedAt: ts}); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	if err := repo.Record(ctx, &persistence.MemoryRetrievalAudit{ID: "retr-z", ProjectID: "p1", Query: "q", RetrievedAt: ts.Add(-time.Hour)}); err != nil {
		t.Fatalf("seed retr-z: %v", err)
	}
	ids := func(rows []*persistence.MemoryRetrievalAudit) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ID
		}
		return out
	}
	rows, err := repo.List(ctx, persistence.MemoryRetrievalAuditFilter{PageSize: 2})
	if err != nil {
		t.Fatalf("List page 1: %v", err)
	}
	assertIDs1612(t, "page 1", ids(rows), "retr-c", "retr-b")
	rows, err = repo.List(ctx, persistence.MemoryRetrievalAuditFilter{PageSize: 2, Offset: 2})
	if err != nil {
		t.Fatalf("List page 2: %v", err)
	}
	assertIDs1612(t, "page 2", ids(rows), "retr-a", "retr-z")
}

func TestMemoryIngestAudit_List_EqualTimestampsOrderByIDWithOffset_1612(t *testing.T) {
	db := newTestDB(t)
	repo := sqlite.NewMemoryIngestAuditRepository(db.DB)
	ctx := context.Background()
	ts := time.Date(2026, 5, 18, 14, 0, 0, 0, time.UTC)
	for _, id := range []string{"ming-a", "ming-b", "ming-c"} {
		if err := repo.Record(ctx, &persistence.MemoryIngestAudit{ID: id, ProjectID: "p1", SourceName: "src", Decision: persistence.MemoryIngestAuditAdmitted, IngestedAt: ts}); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	if err := repo.Record(ctx, &persistence.MemoryIngestAudit{ID: "ming-z", ProjectID: "p1", SourceName: "src", Decision: persistence.MemoryIngestAuditAdmitted, IngestedAt: ts.Add(-time.Hour)}); err != nil {
		t.Fatalf("seed ming-z: %v", err)
	}
	ids := func(rows []*persistence.MemoryIngestAudit) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ID
		}
		return out
	}
	rows, err := repo.List(ctx, persistence.MemoryIngestAuditFilter{PageSize: 2})
	if err != nil {
		t.Fatalf("List page 1: %v", err)
	}
	assertIDs1612(t, "page 1", ids(rows), "ming-c", "ming-b")
	rows, err = repo.List(ctx, persistence.MemoryIngestAuditFilter{PageSize: 2, Offset: 2})
	if err != nil {
		t.Fatalf("List page 2: %v", err)
	}
	assertIDs1612(t, "page 2", ids(rows), "ming-a", "ming-z")
}

func TestInstinct_List_EqualKeysOrderByIDWithOffset_1612(t *testing.T) {
	db := newTestDB(t)
	repo := sqlite.NewInstinctRepository(db.DB)
	ctx := context.Background()
	ts := time.Date(2026, 5, 18, 14, 0, 0, 0, time.UTC)
	// Upsert always inserts confidence 0, so all rows share
	// (confidence, last_seen_at) when LastSeenAt is fixed.
	for _, id := range []string{"ins-a", "ins-b", "ins-c"} {
		if _, err := repo.Upsert(ctx, &persistence.Instinct{
			ID: id, Scope: persistence.InstinctScopeProject, ProjectID: "p1",
			Domain: persistence.InstinctDomainQuality, TriggerKey: "tk-" + id,
			Action: "a", LastSeenAt: ts,
		}); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	if _, err := repo.Upsert(ctx, &persistence.Instinct{
		ID: "ins-z", Scope: persistence.InstinctScopeProject, ProjectID: "p1",
		Domain: persistence.InstinctDomainQuality, TriggerKey: "tk-ins-z",
		Action: "a", LastSeenAt: ts.Add(-time.Hour),
	}); err != nil {
		t.Fatalf("seed ins-z: %v", err)
	}
	proj := "p1"
	ids := func(rows []*persistence.Instinct) []string {
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = r.ID
		}
		return out
	}
	rows, err := repo.List(ctx, persistence.InstinctFilter{ProjectID: &proj, PageSize: 2})
	if err != nil {
		t.Fatalf("List page 1: %v", err)
	}
	assertIDs1612(t, "page 1", ids(rows), "ins-c", "ins-b")
	rows, err = repo.List(ctx, persistence.InstinctFilter{ProjectID: &proj, PageSize: 2, Offset: 2})
	if err != nil {
		t.Fatalf("List page 2: %v", err)
	}
	assertIDs1612(t, "page 2", ids(rows), "ins-a", "ins-z")
}
