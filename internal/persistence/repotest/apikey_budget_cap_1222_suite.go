package repotest

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunAPIKeyBudgetCapSuite checks that a key's spending cap can be changed and
// cleared after minting, and a missing key is ErrAPIKeyNotFound (GitHub
// #1222, per-project API keys design, amendment 2026-12-21).
func RunAPIKeyBudgetCapSuite(t *testing.T, repo persistence.APIKeyRepository) {
	ctx := context.Background()
	id := uniqueID("akey-1222")
	start := 25.0
	if err := repo.Create(ctx, &persistence.APIKey{ID: id, ProjectID: "proj-1222", Name: "companion", KeyHash: uniqueID("h1222"),
		KeyPrefix: "sk-vornik-x", ClientKind: "claude-code", BudgetCapUSD: &start, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("create: %v", err)
	}
	raised := 40.5
	for _, want := range []*float64{&raised, nil} {
		if err := repo.UpdateBudgetCap(ctx, id, want); err != nil {
			t.Fatalf("update to %v: %v", want, err)
		}
		got, err := repo.GetByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case want == nil && got.BudgetCapUSD != nil:
			t.Fatalf("cleared cap reads %v", *got.BudgetCapUSD)
		case want != nil && (got.BudgetCapUSD == nil || *got.BudgetCapUSD != *want):
			t.Fatalf("cap after update to %v: %v", *want, got.BudgetCapUSD)
		}
	}
	if err := repo.UpdateBudgetCap(ctx, "akey-missing-1222", &raised); !errors.Is(err, persistence.ErrAPIKeyNotFound) {
		t.Fatalf("missing key: %v", err)
	}
}
