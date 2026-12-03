package repotest

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// RunProfileRedactSuite pins the operator-profile redaction store (GitHub
// #990, GDPR design §4.28.7) on both drivers: an untouched row loads and
// applies (the JSON guard does not false-fire), including empty notes and {}
// structured; a row edited between load and write is not written; a missing
// profile is ErrNotFound.
func RunProfileRedactSuite(t *testing.T, s datasubject.ProfileRedactor, profiles persistence.OperatorProfileRepository) {
	t.Helper()
	ctx := context.Background()
	id, empty := uniqueID("op"), uniqueID("op")
	if err := profiles.Upsert(ctx, &persistence.OperatorProfile{OperatorID: id, Notes: "Jane Doe is my accountant",
		Structured: []byte(`{"tone":"terse",  "communication_style":"Jane Doe style"}`)}); err != nil {
		t.Fatal(err)
	}
	if err := profiles.Upsert(ctx, &persistence.OperatorProfile{OperatorID: empty}); err != nil {
		t.Fatal(err)
	}
	row, err := s.LoadProfile(ctx, id)
	if err != nil || row.Notes != "Jane Doe is my accountant" || row.Structured == "" {
		t.Fatalf("load = %+v, %v", row, err)
	}
	if wrote, err := s.ApplyProfile(ctx, row, "[person removed] is my accountant", `{"tone":"terse"}`); err != nil || !wrote {
		t.Fatalf("an untouched row did not apply: %v, %v", wrote, err)
	}
	got, err := profiles.Get(ctx, id)
	if err != nil || got.Notes != "[person removed] is my accountant" {
		t.Fatalf("stored = %+v, %v", got, err)
	}
	// The old rendering no longer matches: a concurrent edit is refused.
	if wrote, err := s.ApplyProfile(ctx, row, "x", `{}`); err != nil || wrote {
		t.Fatalf("a stale write applied: %v, %v", wrote, err)
	}
	erow, err := s.LoadProfile(ctx, empty)
	if err != nil {
		t.Fatal(err)
	}
	if wrote, err := s.ApplyProfile(ctx, erow, "", erow.Structured); err != nil || !wrote {
		t.Fatalf("an empty profile did not apply: %v, %v", wrote, err)
	}
	if _, err := s.LoadProfile(ctx, uniqueID("op")); err == nil {
		t.Fatal("a missing profile loaded")
	}
}
