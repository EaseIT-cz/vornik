package cli

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #990 (GDPR design §4.28.2 item 4): an erasure lists the recall
// queries and autonomy decisions that mention the subject, de-duplicated
// across the searched terms, so the report names each as a residual.
type fakeUnlinkable990 struct {
	byTerm map[string][]persistence.UnlinkableMention
	err    error
	terms  []string
}

func (f *fakeUnlinkable990) FindUnlinkableMentions(_ context.Context, term, projectID string, _ int) ([]persistence.UnlinkableMention, error) {
	f.terms = append(f.terms, term+"|"+projectID)
	return f.byTerm[term], f.err
}

func TestListErasureResiduals990(t *testing.T) {
	f := &fakeUnlinkable990{byTerm: map[string][]persistence.UnlinkableMention{
		"Jane Example":     {{Table: "memory_retrieval_audit", RowID: "rq1", ProjectID: "p"}},
		"jane@example.org": {{Table: "memory_retrieval_audit", RowID: "rq1", ProjectID: "p"}, {Table: "autonomy_evaluations", RowID: "ae1", ProjectID: "q"}},
	}}
	got, truncated, err := listErasureResiduals(context.Background(), f, []string{"Jane Example", "jane@example.org"})
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Error("two rows are not a full listing")
	}
	if len(got) != 2 || got[0].RowID != "rq1" || got[1].RowID != "ae1" {
		t.Fatalf("residuals = %+v, want rq1 once and ae1", got)
	}
	for _, q := range f.terms {
		if q[len(q)-1] != '|' {
			t.Errorf("searched %q: the listing must span every project", q)
		}
	}
	if _, _, err := listErasureResiduals(context.Background(), &fakeUnlinkable990{err: errors.New("db down")}, []string{"Jane Example"}); err == nil {
		t.Error("a failed listing must be reported, never read as no residuals")
	}
	if got, _, err := listErasureResiduals(context.Background(), f, nil); err != nil || len(got) != 0 {
		t.Errorf("no terms: %v %v", got, err)
	}
}

// Review a8d6 F3: a table that fills the limit may hold more rows.
func TestListErasureResidualsTruncated990(t *testing.T) {
	many := make([]persistence.UnlinkableMention, erasureResidualLimit)
	for i := range many {
		many[i] = persistence.UnlinkableMention{Table: "memory_retrieval_audit", RowID: fmt.Sprintf("rq%d", i)}
	}
	_, truncated, err := listErasureResiduals(context.Background(), &fakeUnlinkable990{byTerm: map[string][]persistence.UnlinkableMention{"Jane Example": many}}, []string{"Jane Example"})
	if err != nil || !truncated {
		t.Fatalf("a full listing must be marked truncated: %v %v", truncated, err)
	}
}
