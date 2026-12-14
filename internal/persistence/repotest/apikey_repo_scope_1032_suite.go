package repotest

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunAPIKeyRepoScopeSuite checks that a key's default repo scope can be changed and
// cleared after creation, and a missing key is ErrAPIKeyNotFound (GitHub
// #1032, LLD 25 F5.4).
func RunAPIKeyRepoScopeSuite(t *testing.T, repo persistence.APIKeyRepository) {
	ctx := context.Background()
	id := uniqueID("akey-1032")
	if err := repo.Create(ctx, &persistence.APIKey{ID: id, ProjectID: "proj-1032", Name: "connector", KeyHash: uniqueID("h1032"),
		KeyPrefix: "sk-vornik-x", ClientKind: "claude-connector", DefaultRepoScope: "github.com/acme/old", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatalf("create: %v", err)
	}
	for _, scope := range []string{"github.com/acme/new", ""} {
		if err := repo.UpdateDefaultRepoScope(ctx, id, scope); err != nil {
			t.Fatalf("update to %q: %v", scope, err)
		}
		got, err := repo.GetByID(ctx, id)
		if err != nil || got.DefaultRepoScope != scope {
			t.Fatalf("after update to %q: %q, %v", scope, got.DefaultRepoScope, err)
		}
	}
	if err := repo.UpdateDefaultRepoScope(ctx, "akey-missing-1032", "x"); !errors.Is(err, persistence.ErrAPIKeyNotFound) {
		t.Fatalf("missing key: %v", err)
	}
}
