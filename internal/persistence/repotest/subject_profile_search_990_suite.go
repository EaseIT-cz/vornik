package repotest

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// RunSubjectProfileSearchSuite pins the free-text backstop over
// operator_profile (GitHub #990, GDPR design §4.28.2 item 3) on both drivers:
// a name in the notes or in a structured value is found, the snippet comes
// from the column holding it, a restricted profile is skipped, a project
// filter leaves profiles out (they belong to no project), the row filter
// works, and a forged table is refused.
func RunSubjectProfileSearchSuite(t *testing.T, search persistence.SubjectTextSearch, profiles persistence.OperatorProfileRepository, seed TextTableSeeder) {
	t.Helper()
	ctx := context.Background()
	term := uniqueID("Zelda")
	inNotes, inStructured, restricted := uniqueID("op"), uniqueID("op"), uniqueID("op")
	for id, p := range map[string]*persistence.OperatorProfile{
		inNotes:      {OperatorID: inNotes, Notes: "met " + term + " at the office"},
		inStructured: {OperatorID: inStructured, Structured: []byte(`{"partner":"` + term + `"}`)},
		restricted:   {OperatorID: restricted, Notes: "also " + term},
	} {
		if err := profiles.Upsert(ctx, p); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	if _, err := seed.Restrict(ctx, persistence.LinkedTableOperatorProfile, restricted, ""); err != nil {
		t.Fatal(err)
	}
	q := persistence.SubjectTextQuery{SubjectID: uniqueID("ds"), Term: term, Table: persistence.LinkedTableOperatorProfile}
	got, err := search.FindMentions(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]persistence.SubjectTextMention{}
	for _, m := range got {
		byID[m.RowID] = m
	}
	if len(byID) != 2 || !strings.Contains(byID[inNotes].Content, "office") || !strings.Contains(byID[inStructured].Content, "partner") {
		t.Fatalf("mentions = %+v", got)
	}
	if _, ok := byID[restricted]; ok {
		t.Fatal("a restricted profile was found")
	}
	q.ProjectID = "some-project"
	if got, err := search.FindMentions(ctx, q); err != nil || len(got) != 0 {
		t.Fatalf("a project filter found profiles: %d, %v", len(got), err)
	}
	q.ProjectID, q.RowID = "", inNotes
	if got, err := search.FindMentions(ctx, q); err != nil || len(got) != 1 || got[0].RowID != inNotes {
		t.Fatalf("row filter = %+v, %v", got, err)
	}
	if _, err := search.FindMentions(ctx, persistence.SubjectTextQuery{Term: term, Table: "tasks"}); err == nil {
		t.Fatal("a forged table was searched")
	}
}
