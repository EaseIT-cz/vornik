package repotest

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunSubjectUnlinkableSuite pins the backstop's listing of the two audit
// tables a link cannot name (GitHub #990, GDPR design §4.28.2 item 4) on both
// drivers: a recall query and an autonomy reason that contain the term are
// listed by id, case-insensitively and literally (% and _ match themselves),
// the project filter works, and other rows are not listed. exec runs the
// driver's own INSERT (placeholders differ).
func RunSubjectUnlinkableSuite(t *testing.T, search *persistence.SQLSubjectTextSearch, exec func(ctx context.Context, q string, args ...any) error, ph func(n int) string) {
	t.Helper()
	ctx := context.Background()
	term := uniqueID("Tyrion")
	proj := uniqueID("proj")
	mra, ae, other := uniqueID("mra"), uniqueID("ae"), uniqueID("mra")
	at := time.Now().UTC()
	if err := exec(ctx, "INSERT INTO memory_retrieval_audit (id, project_id, query, retrieved_at) VALUES ("+ph(1)+", "+ph(2)+", "+ph(3)+", "+ph(4)+")",
		mra, proj, "what did "+term+" say", at); err != nil {
		t.Fatal(err)
	}
	if err := exec(ctx, "INSERT INTO memory_retrieval_audit (id, project_id, query, retrieved_at) VALUES ("+ph(1)+", "+ph(2)+", "+ph(3)+", "+ph(4)+")",
		other, proj, "unrelated question 100%", at); err != nil {
		t.Fatal(err)
	}
	if err := exec(ctx, "INSERT INTO autonomy_evaluations (id, project_id, outcome, reason, created_at) VALUES ("+ph(1)+", "+ph(2)+", 'skip', "+ph(3)+", "+ph(4)+")",
		ae, proj, "waiting for "+term+"'s reply", at); err != nil {
		t.Fatal(err)
	}
	got, err := search.FindUnlinkableMentions(ctx, term, proj, 20)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, m := range got {
		ids[m.RowID] = m.Table
	}
	if len(ids) != 2 || ids[mra] != persistence.UnlinkableRecallQueries || ids[ae] != persistence.UnlinkableAutonomyDecisions {
		t.Fatalf("listed %+v", got)
	}
	if got, err := search.FindUnlinkableMentions(ctx, "%", proj, 20); err != nil || len(got) != 1 || got[0].RowID != other {
		t.Fatalf("a literal %% listed %+v, %v", got, err)
	}
	if got, err := search.FindUnlinkableMentions(ctx, term, "another-project", 20); err != nil || len(got) != 0 {
		t.Fatalf("project filter listed %+v, %v", got, err)
	}
}
