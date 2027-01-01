package memory

import "testing"

func TestTokenSet(t *testing.T) {
	got := tokenSet("Go is great, Go is fast! go-runs-fine")
	for _, want := range []string{"great", "fast", "runs", "fine"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	// "go" is length 2 → excluded by the floor.
	if _, ok := got["go"]; ok {
		t.Errorf("'go' should be filtered (len<3)")
	}
	if _, ok := got["is"]; ok {
		t.Errorf("'is' should be filtered (len<3)")
	}
	// Empty input.
	if got := tokenSet(""); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
	// Punctuation-only input.
	if got := tokenSet("!!! ... ???"); len(got) != 0 {
		t.Fatalf("punct: %v", got)
	}
}

func TestJaccard(t *testing.T) {
	a := tokenSet("alpha beta gamma")
	b := tokenSet("alpha beta gamma")
	if got := jaccard(a, b); got != 1.0 {
		t.Fatalf("identical: %v", got)
	}
	if got := jaccard(a, tokenSet("delta epsilon")); got != 0.0 {
		t.Fatalf("disjoint: %v", got)
	}
	// Empty maps.
	if got := jaccard(nil, a); got != 0 {
		t.Fatal("empty a")
	}
	if got := jaccard(a, nil); got != 0 {
		t.Fatal("empty b")
	}
	// Partial overlap: {a,b,c} vs {b,c,d} → 2/4 = 0.5.
	got := jaccard(tokenSet("alpha beta gamma"), tokenSet("beta gamma delta"))
	if got < 0.49 || got > 0.51 {
		t.Fatalf("partial: %v", got)
	}
	// Swap so the smaller-map branch is taken from the other side.
	got = jaccard(tokenSet("beta gamma delta epsilon zeta"), tokenSet("alpha beta gamma"))
	if got < 0.1 || got > 0.4 {
		t.Fatalf("unbalanced: %v", got)
	}
}
