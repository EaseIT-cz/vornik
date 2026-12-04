package datasubject

import (
	"strings"
	"testing"
)

// GitHub #990 (GDPR design §4.28.2 item 4): recall queries and autonomy
// decisions that mention the subject cannot be linked, so erasure does not
// reach them; the report names each as a residual and the narrative says so.
func TestNarrativeNamesUnlinkableResiduals990(t *testing.T) {
	r := &ErasureResult{RowsDeleted: 1, Deleted: []DeletedRecord{{Table: TableTaskMessages, RowID: "m1"}},
		UnlinkableResiduals: []UnlinkableResidual{
			{Table: "memory_retrieval_audit", RowID: "rq1", ProjectID: "p"},
			{Table: "autonomy_evaluations", RowID: "ae1", ProjectID: "p"},
		}}
	n := r.Narrative(nil)
	var residual []NarrativeEntry
	for _, e := range n.Entries {
		if e.Outcome == NarrativeUnlinkedResidual {
			residual = append(residual, e)
		}
	}
	if len(residual) != 2 || residual[0].RowID != "rq1" || residual[1].RowID != "ae1" {
		t.Fatalf("residual entries = %+v", residual)
	}
	if residual[0].What == "memory_retrieval_audit" || residual[1].What == "autonomy_evaluations" {
		t.Errorf("a residual must be described in plain words, got %q / %q", residual[0].What, residual[1].What)
	}
	if !strings.Contains(n.Summary, "2 internal log entr") {
		t.Errorf("the summary must say residuals remain: %q", n.Summary)
	}
	if !r.Complete() {
		t.Error("residuals are purged on schedule, not an erasure failure: Complete stays true")
	}
	if strings.Contains((&ErasureResult{RowsDeleted: 1}).Narrative(nil).Summary, "log entr") {
		t.Error("no residuals: the summary must not mention them")
	}
}
