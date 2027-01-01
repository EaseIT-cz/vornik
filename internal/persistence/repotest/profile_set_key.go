package repotest

import (
	"context"
	"encoding/json"
	"errors"

	"vornik.io/vornik/internal/persistence"
)

// SetProfileKey is SetKey for an in-memory test double, over its Get and
// Upsert. The real rule (one statement) is pinned by RunOperatorProfileSuite.
func SetProfileKey(ctx context.Context, repo persistence.OperatorProfileRepository, operatorID, key, value string) error {
	p, err := repo.Get(ctx, operatorID)
	if errors.Is(err, persistence.ErrNotFound) {
		p, err = &persistence.OperatorProfile{OperatorID: operatorID}, nil
	}
	if err != nil {
		return err
	}
	if key == "notes" {
		p.Notes = value
		return repo.Upsert(ctx, p)
	}
	m := map[string]any{}
	if len(p.Structured) > 0 {
		if err := json.Unmarshal(p.Structured, &m); err != nil {
			return err
		}
	}
	m[key] = value
	if value == "" {
		delete(m, key)
	}
	if p.Structured, err = json.Marshal(m); err != nil {
		return err
	}
	return repo.Upsert(ctx, p)
}
