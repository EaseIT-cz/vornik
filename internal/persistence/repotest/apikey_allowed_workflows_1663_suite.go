package repotest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunAPIKeyAllowedWorkflowsSuite pins UpdateAllowedWorkflows on both backends:
// what an administrator narrows a key to is what the next request reads. GitHub
// #1663: every caller was tested against a fake, so neither query ever ran.
//
// nil and an empty list differ on purpose: nil means every workflow.
//
// storeRaw writes the column as it is. A stored list nobody can read allows no
// workflow (GitHub #1780): it read as an empty list, which a delegation takes
// for every workflow.
func RunAPIKeyAllowedWorkflowsSuite(t *testing.T, repo persistence.APIKeyRepository, storeRaw func(keyID, raw string) error) {
	t.Helper()
	ctx := context.Background()
	mk := func() *persistence.APIKey {
		k := &persistence.APIKey{ID: uniqueID("akey"), ProjectID: uniqueID("proj"), Name: uniqueID("key"),
			KeyHash: uniqueID("hash"), KeyPrefix: "sk-vornik-xx", CreatedAt: time.Now().UTC()}
		wantOK(t, "Create", repo.Create(ctx, k))
		return k
	}
	key, other := mk(), mk()
	read := func(k *persistence.APIKey) []string {
		got, err := repo.LookupActiveByHash(ctx, k.KeyHash) // what the sign-in of a request reads
		wantOK(t, "LookupActiveByHash", err)
		return got.AllowedWorkflows
	}
	for _, want := range [][]string{{"review", `odd "name"`}, {"review"}, {}, nil} {
		wantOK(t, "UpdateAllowedWorkflows", repo.UpdateAllowedWorkflows(ctx, key.ID, want))
		if got := read(key); !slices.Equal(got, want) || (got == nil) != (want == nil) {
			t.Errorf("allowed workflows read back as %#v, want %#v", got, want)
		}
		if got := read(other); got != nil {
			t.Errorf("another key was limited too: %#v", got)
		}
	}
	for _, raw := range []string{`not json`, `["review"`, `["review", 1]`, `{}`, `null`, ``} {
		wantOK(t, "storeRaw", storeRaw(key.ID, raw))
		if got := read(key); !slices.Equal(got, []string{persistence.UnreadableKeyList}) {
			t.Errorf("SECURITY: the stored list %q reads as %#v, want one that names no workflow", raw, got)
		}
	}
	if err := repo.UpdateAllowedWorkflows(ctx, uniqueID("absent"), []string{"review"}); !errors.Is(err, persistence.ErrAPIKeyNotFound) {
		t.Errorf("an unknown key: %v, want ErrAPIKeyNotFound", err)
	}
	if err := repo.UpdateAllowedWorkflows(ctx, "", nil); err == nil {
		t.Error("an empty key id was accepted")
	}
}
