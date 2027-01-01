package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1155: work a key left behind runs only while the key itself would
// still authenticate, and a failed owner lookup refuses.
func TestAdmitKeyRow1155(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	owner := func(a OwnerAccess, err error) OwnerAccessCheck {
		return func(context.Context, string) (OwnerAccess, error) { return a, err }
	}
	granted := OwnerAccess{Mapped: true, Projects: []string{"p"}}
	for name, c := range map[string]struct {
		row   persistence.APIKey
		check OwnerAccessCheck
		ok    bool
	}{
		"live, no accounts":      {persistence.APIKey{ProjectID: "p"}, nil, true},
		"live, owner granted":    {persistence.APIKey{ProjectID: "p"}, owner(granted, nil), true},
		"revoked":                {persistence.APIKey{ProjectID: "p", RevokedAt: &past}, nil, false},
		"expired":                {persistence.APIKey{ProjectID: "p", ExpiresAt: &past}, nil, false},
		"owner disabled":         {persistence.APIKey{ProjectID: "p"}, owner(OwnerAccess{Mapped: true, Disabled: true, Projects: []string{"p"}}, nil), false},
		"owner lost the project": {persistence.APIKey{ProjectID: "p"}, owner(OwnerAccess{Mapped: true, Projects: []string{"q"}}, nil), false},
		"owner lookup failed":    {persistence.APIKey{ProjectID: "p"}, owner(granted, errors.New("db down")), false},
	} {
		if err := AdmitKeyRow(context.Background(), &c.row, c.check); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
