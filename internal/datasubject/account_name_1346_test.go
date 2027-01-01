package datasubject

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// GitHub #1346, found in review 2026-12-25: an erasure left the person's name on
// the account and no report said so. The store's side runs on both drivers in
// repotest.RunDataSubjectAccountNameSuite.

func accountPlan(t *testing.T, g ErasureGround, items ...Item) *ErasurePlan {
	t.Helper()
	p, err := PlanErasure(Request{ID: "r", SubjectID: "s", Kind: RequestErasure, State: StateVerified,
		VerifiedAt: time.Now(), VerifiedBy: "op", ErasureGround: g}, items, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlanErasure_AnAccountIsNeverDeleted(t *testing.T) {
	for _, g := range []ErasureGround{GroundObjection, GroundUnlawfulProcessing} {
		for _, e := range []Exclusivity{ExclusiveRow, SharedRow} {
			p := accountPlan(t, g, Item{Table: TableUsers, RowID: "u", Exclusivity: e})
			if p.Actions[0].Disposition != DispositionAnonymise || p.DeleteCount() != 0 || p.AnonymiseCount() != 1 {
				t.Errorf("%s/%s: %+v", g, e, p.Actions[0])
			}
		}
	}
}

func TestPlanErasure_SaysWhetherTheNameGoes(t *testing.T) {
	account := Item{Table: TableUsers, RowID: "u", Exclusivity: ExclusiveRow, SignIns: []string{"i1", "i2"}}
	i1 := Item{Table: TableUserIdentities, RowID: "i1", Exclusivity: ExclusiveRow}
	i2 := Item{Table: TableUserIdentities, RowID: "i2", Exclusivity: ExclusiveRow}
	i2shared := i2
	i2shared.Exclusivity = SharedRow // redacted, so it is deferred and stays
	for name, tc := range map[string]struct {
		items []Item
		want  string
	}{
		"all sign-ins go":   {[]Item{i1, i2, account}, "is replaced"},
		"one is left":       {[]Item{i1, account}, "KEPT: 1 sign-in"},
		"one is redacted":   {[]Item{i1, i2shared, account}, "KEPT: 1 sign-in"},
		"nothing is linked": {[]Item{account}, "KEPT: 2 sign-in"},
	} {
		p := accountPlan(t, GroundObjection, tc.items...)
		if got := p.Actions[len(p.Actions)-1].Reason; !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

type rowsOnly struct{}

func (rowsOnly) DeleteRow(context.Context, LinkableTable, string) error { return nil }

type accountRows struct {
	rowsOnly
	out AccountNameOutcome
	err error
}

func (a accountRows) AnonymiseAccount(context.Context, string) (AccountNameOutcome, error) {
	return a.out, a.err
}

type noCascade struct{}

func (noCascade) EraseDocument(context.Context, string) (ArtifactErasureCounts, string, error) {
	return ArtifactErasureCounts{}, "", nil
}

func (noCascade) EraseArtifact(context.Context, string) (ArtifactErasureCounts, error) {
	return ArtifactErasureCounts{}, nil
}

func TestExecute_ReportsTheAccountName(t *testing.T) {
	plan := accountPlan(t, GroundObjection, Item{Table: TableUsers, RowID: "u", Exclusivity: ExclusiveRow})
	run := func(rows RowDeleter) (*ErasureResult, error) {
		return (&Executor{Rows: rows, Artifacts: noCascade{}}).Execute(context.Background(), plan)
	}
	for _, tc := range []struct {
		out     AccountNameOutcome
		outcome string
		summary bool
	}{
		{AccountNameOutcome{AccountID: "u", Replaced: true}, NarrativeAccountNameReplaced, false},
		{AccountNameOutcome{AccountID: "u", SignInsLeft: 1}, NarrativeAccountNameKept, true},
	} {
		res, err := run(accountRows{out: tc.out})
		if err != nil || !res.Complete() || res.RowsDeleted != 0 {
			t.Fatalf("%+v %v", res, err)
		}
		n := res.Narrative(plan)
		if len(n.Entries) != 1 || n.Entries[0].Outcome != tc.outcome || n.Entries[0].RowID != "u" {
			t.Errorf("entries = %+v", n.Entries)
		}
		if strings.Contains(n.Summary, "was kept") != tc.summary {
			t.Errorf("summary = %q", n.Summary)
		}
	}
	// A name that may still be there never reads as a finished erasure.
	for _, rows := range []RowDeleter{rowsOnly{}, accountRows{err: errors.New("db down")}} {
		if res, err := run(rows); err == nil || res.Complete() {
			t.Errorf("%T: the request would be closed with the name in place", rows)
		}
	}
}

// The task entry cited a legal obligation to keep the record; there is none.
func TestTasksEntryClaimsNoExemption(t *testing.T) {
	got := UncoveredTable["tasks"]
	if strings.Contains(got, "17(3)(b)") || !strings.Contains(got, "sweeper off") {
		t.Errorf("tasks entry: %q", got)
	}
}
