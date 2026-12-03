package tierlimit

// Acceptance suite for rw-06-tiered-limiter (benchmark design, amendment
// #260/#790; §12.24). Written from the task's specification, never shown to
// the agents. Pinned API (all in the prompt):
//   type Tier struct{ Name string; Capacity int; RefillPerSecond float64 }
//   func New(tiers []Tier, now func() time.Time) (*Limiter, error)
//   func (l *Limiter) Assign(key, tier string) error
//   func (l *Limiter) Allow(key string, cost int) (bool, error)
//   func (l *Limiter) Refund(key string, n int) error
//   func (l *Limiter) Stats(key string) (allowed, denied int, err error)
//   var ErrUnknownTier, ErrUnknownKey error
// A key starts full; tokens refill continuously at RefillPerSecond, never
// above Capacity; a denied Allow takes nothing.

import (
	"errors"
	"testing"
	"time"
)

type accClock struct{ t time.Time }

func (c *accClock) now() time.Time       { return c.t }
func (c *accClock) step(d time.Duration) { c.t = c.t.Add(d) }

func accNew(t *testing.T) (*Limiter, *accClock) {
	t.Helper()
	c := &accClock{t: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}
	l, err := New([]Tier{{Name: "small", Capacity: 3, RefillPerSecond: 1}, {Name: "big", Capacity: 10, RefillPerSecond: 5}}, c.now)
	if err != nil {
		t.Fatal(err)
	}
	return l, c
}

func accAllow(t *testing.T, l *Limiter, key string, cost int) bool {
	t.Helper()
	ok, err := l.Allow(key, cost)
	if err != nil {
		t.Fatalf("Allow(%q, %d): %v", key, cost, err)
	}
	return ok
}

func accDrain(t *testing.T, l *Limiter, key string) int {
	t.Helper()
	n := 0
	for accAllow(t, l, key, 1) {
		n++
		if n > 1000 {
			t.Fatal("the bucket never empties")
		}
	}
	return n
}

func TestAcceptance_AKeyStartsFullAndADenialTakesNothing(t *testing.T) {
	l, _ := accNew(t)
	_ = l.Assign("k", "small")
	if n := accDrain(t, l, "k"); n != 3 {
		t.Fatalf("drained %d, want 3", n)
	}
	if a, d, _ := l.Stats("k"); a != 3 || d != 1 {
		t.Fatalf("Stats = %d allowed, %d denied; want 3 and 1", a, d)
	}
}

func TestAcceptance_TokensRefillContinuously(t *testing.T) {
	l, c := accNew(t)
	_ = l.Assign("k", "small")
	accDrain(t, l, "k")
	c.step(1500 * time.Millisecond) // 1.5 tokens
	if !accAllow(t, l, "k", 1) || accAllow(t, l, "k", 1) {
		t.Fatal("after 1.5 s exactly one token must be available")
	}
	c.step(500 * time.Millisecond) // the 0.5 left plus 0.5
	if !accAllow(t, l, "k", 1) {
		t.Fatal("the fractional remainder was lost")
	}
}

func TestAcceptance_RefillAndRefundNeverExceedCapacity(t *testing.T) {
	l, c := accNew(t)
	_ = l.Assign("k", "small")
	c.step(100 * time.Second)
	if n := accDrain(t, l, "k"); n != 3 {
		t.Fatalf("after a long idle drained %d, want the capacity 3", n)
	}
	_ = l.Assign("r", "small")
	if err := l.Refund("r", 5); err != nil {
		t.Fatal(err)
	}
	if n := accDrain(t, l, "r"); n != 3 {
		t.Fatalf("a refund on a full bucket: drained %d, want 3", n)
	}
	_ = l.Assign("s", "small")
	_ = accAllow(t, l, "s", 1)     // 2 left
	c.step(600 * time.Millisecond) // 2.6
	_ = l.Refund("s", 1)           // capped at 3, not 3.6
	if n := accDrain(t, l, "s"); n != 3 {
		t.Fatalf("refund after a refill: drained %d, want 3", n)
	}
}

func TestAcceptance_ReassignmentCapsTheTokens(t *testing.T) {
	l, _ := accNew(t)
	_ = l.Assign("k", "big")
	if err := l.Assign("k", "small"); err != nil {
		t.Fatal(err)
	}
	if n := accDrain(t, l, "k"); n != 3 {
		t.Fatalf("moved from big to small: drained %d, want 3", n)
	}
}

func TestAcceptance_UnknownTiersKeysAndBadCostsAreRefused(t *testing.T) {
	l, _ := accNew(t)
	if err := l.Assign("k", "gold"); !errors.Is(err, ErrUnknownTier) {
		t.Errorf("Assign to an unknown tier: %v", err)
	}
	if _, err := l.Allow("nobody", 1); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("Allow on an unassigned key: %v", err)
	}
	if err := l.Refund("nobody", 1); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("Refund on an unassigned key: %v", err)
	}
	_ = l.Assign("k", "small")
	if _, err := l.Allow("k", 0); err == nil {
		t.Error("a cost of 0 was accepted")
	}
	if ok, err := l.Allow("k", 4); err != nil || ok {
		t.Errorf("a cost above capacity is a denial, not an error: %v, %v", ok, err)
	}
}

func TestAcceptance_NewRefusesABadTierList(t *testing.T) {
	now := func() time.Time { return time.Time{} }
	for _, tiers := range [][]Tier{
		{{Name: "a", Capacity: 1, RefillPerSecond: 1}, {Name: "a", Capacity: 2, RefillPerSecond: 1}},
		{{Name: "z", Capacity: 0, RefillPerSecond: 1}},
		{{Name: "n", Capacity: 1, RefillPerSecond: -1}},
		{{Name: "", Capacity: 1, RefillPerSecond: 1}},
	} {
		if _, err := New(tiers, now); err == nil {
			t.Errorf("New(%+v) accepted a bad tier list", tiers)
		}
	}
}
