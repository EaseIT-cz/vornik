package companionevents

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

type recordingRepo struct {
	persistence.CompanionEventRepository
	got []Event
}

func (r *recordingRepo) Record(_ context.Context, _ persistence.DBTX, ev Event) (int64, bool, error) {
	r.got = append(r.got, ev)
	return int64(len(r.got)), true, nil
}

// GitHub #1115 (design section C): every kind and state of the closed
// vocabulary is accepted, and anything outside it is refused before it
// reaches the table.
func TestValidate_ClosedVocabulary(t *testing.T) {
	for kind, states := range States {
		for _, s := range states {
			if err := Validate(Event{Kind: kind, SubjectID: "x", State: s}); err != nil {
				t.Errorf("%s/%s refused: %v", kind, s, err)
			}
		}
	}
	for name, ev := range map[string]Event{
		"unknown kind":    {Kind: "gap", SubjectID: "x", State: "events_lost"},
		"unknown state":   {Kind: KindApproval, SubjectID: "x", State: "pending"},
		"other kind's":    {Kind: KindRun, SubjectID: "x", State: "approved"},
		"missing subject": {Kind: KindRun, State: "completed"},
	} {
		if err := Validate(ev); err == nil {
			t.Errorf("%s: accepted %+v", name, ev)
		}
	}
	if len(States) != 6 {
		t.Errorf("kinds = %d, want the six of the schema's CHECK", len(States))
	}
}

func TestRecord_ValidatesBeforeWriting(t *testing.T) {
	repo := &recordingRepo{}
	ctx := context.Background()
	if _, _, err := Record(ctx, repo, nil, Event{Kind: KindApproval, SubjectID: "apr1", State: "nope"}); err == nil {
		t.Fatal("an unknown state was recorded")
	}
	if len(repo.got) != 0 {
		t.Fatalf("refused event reached the repository: %+v", repo.got)
	}
	id, inserted, err := Record(ctx, repo, nil, Event{Kind: KindApproval, SubjectID: "apr1", State: "approved", Namespace: "ns"})
	if err != nil || id != 1 || !inserted || len(repo.got) != 1 {
		t.Fatalf("Record = %d %v %v, got %+v", id, inserted, err, repo.got)
	}
}

func TestBudgetDedupeKey_OnePerProjectPerUTCDay(t *testing.T) {
	late := time.Date(2026, 12, 16, 23, 30, 0, 0, time.FixedZone("x", -3*3600)) // 02:30 UTC on the 17th
	if got := BudgetDedupeKey("p1", late); got != "budget:p1:2026-12-17" {
		t.Errorf("key = %q", got)
	}
	if !strings.HasPrefix(BudgetDedupeKey("p2", late), "budget:p2:") {
		t.Error("project not in the key")
	}
}
