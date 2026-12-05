package aimark

import (
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1009 (post-quantum readiness design §2.2): mark verification
// dispatches on the key's algorithm, so a post-quantum key can join the key
// list later without changing the mark format.
func TestVerifyDispatchesOnAlgorithm1009(t *testing.T) {
	s := NewSigner(make([]byte, 32))
	compact, _, err := s.Sign(ForContent([]byte("x"), "email", "dev", time.Unix(0, 0)))
	if err != nil {
		t.Fatal(err)
	}
	keys := s.Keys()
	if keys[s.KID()].Alg != AlgEd25519 {
		t.Fatalf("the signer's key carries algorithm %q", keys[s.KID()].Alg)
	}
	if _, err := Verify(compact, keys); err != nil {
		t.Fatalf("a mark signed today must verify: %v", err)
	}
	// The same key bytes under an algorithm Vornik does not know: refused,
	// never verified as Ed25519.
	k := keys[s.KID()]
	k.Alg = "ML-DSA-65"
	if _, err := Verify(compact, Keys{s.KID(): k}); err == nil || !strings.Contains(err.Error(), "algorithm") {
		t.Fatalf("an unknown algorithm must be refused: %v", err)
	}
	// Stored keys are Ed25519 today, and the endpoint reports that.
	row := persistence.AIMarkKey{KID: s.KID(), PublicKey: s.PublicKey()}
	if got := KeysFrom([]persistence.AIMarkKey{row})[s.KID()]; got.Alg != AlgEd25519 {
		t.Fatalf("a stored key reads as %q", got.Alg)
	}
	if AlgOf(row) != AlgEd25519 || AlgOf(persistence.AIMarkKey{PublicKey: []byte{1, 2}}) != "" {
		t.Fatal("AlgOf must name Ed25519 for a 32-byte key and nothing for an unknown one")
	}
}
