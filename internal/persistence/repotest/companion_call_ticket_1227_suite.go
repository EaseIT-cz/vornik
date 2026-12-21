package repotest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunCompanionCallTicketSuite is the call-ticket contract both drivers keep
// (GitHub #1227; LLD 25, Amendment 2026-12-21).
func RunCompanionCallTicketSuite(t *testing.T, repo persistence.CompanionCallTickets, keys persistence.APIKeyRepository) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	key := func() string {
		id := uniqueID("akey-1227")
		if err := keys.Create(ctx, &persistence.APIKey{ID: id, ProjectID: "proj-1227", Name: "companion", KeyHash: uniqueID("h1227"),
			KeyPrefix: "sk-vornik-x", ClientKind: "claude-code", CreatedAt: now}); err != nil {
			t.Fatalf("create key: %v", err)
		}
		return id
	}
	mint := func(t *testing.T, keyID string, expires time.Time) string {
		h := uniqueID("th")
		if err := repo.CreateCallTicket(ctx, persistence.CompanionCallTicket{TicketHash: h, KeyID: keyID, Tool: "delegate",
			CreatedAt: now, ExpiresAt: expires}); err != nil {
			t.Fatal(err)
		}
		return h
	}

	t.Run("a live ticket is consumed once", func(t *testing.T) {
		k := key()
		h := mint(t, k, now.Add(5*time.Minute))
		got, err := repo.ConsumeCallTicket(ctx, h, now)
		if err != nil || got.KeyID != k || got.Tool != "delegate" || got.UsedAt == nil {
			t.Fatalf("first consume: %+v, %v", got, err)
		}
		if _, err := repo.ConsumeCallTicket(ctx, h, now); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("second consume: %v, want ErrNotFound", err)
		}
	})
	t.Run("an expired or unknown ticket is not found", func(t *testing.T) {
		h := mint(t, key(), now.Add(-time.Second))
		if _, err := repo.ConsumeCallTicket(ctx, h, now); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("expired: %v", err)
		}
		if _, err := repo.ConsumeCallTicket(ctx, uniqueID("nope"), now); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("unknown: %v", err)
		}
	})
	t.Run("of concurrent consumers exactly one wins", func(t *testing.T) {
		h := mint(t, key(), now.Add(5*time.Minute))
		const n = 8
		var wg sync.WaitGroup
		var mu sync.Mutex
		wins := 0
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := repo.ConsumeCallTicket(ctx, h, now)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					wins++
				case errors.Is(err, persistence.ErrNotFound):
				default:
					t.Errorf("consume: %v", err)
				}
			}()
		}
		wg.Wait()
		if wins != 1 {
			t.Fatalf("%d of %d consumers won, want 1", wins, n)
		}
	})
	t.Run("only unused unexpired tickets count as live", func(t *testing.T) {
		k := key()
		mint(t, k, now.Add(5*time.Minute))
		mint(t, k, now.Add(5*time.Minute))
		mint(t, k, now.Add(-time.Second))
		used := mint(t, k, now.Add(5*time.Minute))
		if _, err := repo.ConsumeCallTicket(ctx, used, now); err != nil {
			t.Fatal(err)
		}
		if n, err := repo.CountLiveCallTickets(ctx, k, now); err != nil || n != 2 {
			t.Fatalf("live = %d, %v; want 2", n, err)
		}
	})
}
