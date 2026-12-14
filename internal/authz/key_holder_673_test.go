package authz

import (
	"context"
	"testing"
)

// GitHub #673 slice 4b2: the console lists and revokes Connected apps only on
// keys the signed-in user alone holds.
func TestKeyHeldOnlyBy(t *testing.T) {
	repo := newMemRepo()
	repo.bindings["api_key:akey_mine"] = "user_alice"
	repo.bindings["api_key:akey_bobs"] = "user_bob"
	repo.bindings["api_key:akey_gone"] = "user_alice"
	repo.revoked["api_key:akey_gone"] = true
	a := NewAccounts(repo, &memAudit{})
	ctx := context.Background()

	for _, tc := range []struct {
		key, user string
		want      bool
	}{
		{"akey_mine", "user_alice", true},
		{"akey_bobs", "user_alice", false},
		{"akey_gone", "user_alice", false},
		{"akey_unbound", "user_alice", false},
		{"akey_mine", "", false},
	} {
		got, err := a.KeyHeldOnlyBy(ctx, tc.key, tc.user)
		if err != nil || got != tc.want {
			t.Errorf("KeyHeldOnlyBy(%s, %q) = %v, %v; want %v", tc.key, tc.user, got, err, tc.want)
		}
	}
}
