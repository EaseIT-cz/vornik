package verification

import (
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// The slice-1 classifier of the verified-outcome learning design
// (2026-12-11-verified-outcome-learning-design.md, amendment "slice 1 is a
// report over the tables that exist", GitHub #1062).

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// verdicts builds n verdicts of one source for tasks task-<from>..task-<from+n-1>,
// the first `fails` of them failing, one minute apart (later index = newer).
func verdicts(source string, from, n, fails int) []persistence.TaskVerdict {
	out := make([]persistence.TaskVerdict, 0, n)
	for i := 0; i < n; i++ {
		v := persistence.TaskVerdictPass
		if i < fails {
			v = persistence.TaskVerdictFail
		}
		out = append(out, persistence.TaskVerdict{
			TaskID: fmt.Sprintf("task-%03d", from+i), ProjectID: "p", WorkflowID: "wf",
			Source: source, Verdict: v, RecordedAt: t0.Add(time.Duration(from+i) * time.Minute),
		})
	}
	return out
}

func onlyRow(t *testing.T, rows []Row, source string) Row {
	t.Helper()
	var found []Row
	for _, r := range rows {
		if r.Source == source {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one %s row, got %d: %+v", source, len(found), rows)
	}
	return found[0]
}

func TestClassify_SufficiencyAndSaturation_1062(t *testing.T) {
	cases := []struct {
		name      string
		n, fails  int
		wantState string
	}{
		{"29 decided tasks are insufficient", 29, 10, StateInsufficient},
		{"261 passes of 261 are saturated", 261, 0, StateSaturated},
		{"30 tasks with 3 fails are informative (exactly 10%)", 30, 3, StateInformative},
		{"30 tasks with 2 fails are saturated (under 10%)", 30, 2, StateSaturated},
		{"all fails are saturated too", 40, 40, StateSaturated},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			row := onlyRow(t, Classify(verdicts(persistence.TaskVerdictSourceJudge, 0, c.n, c.fails)), persistence.TaskVerdictSourceJudge)
			if row.State != c.wantState {
				t.Fatalf("state = %s, want %s (%+v)", row.State, c.wantState, row)
			}
		})
	}
}

func TestClassify_OnlyTheLatestFiftyDecidedCount_1062(t *testing.T) {
	// 60 verdicts: the 10 oldest are the only fails. The window keeps the
	// newest 50, all passes, so the source is saturated over the window.
	row := onlyRow(t, Classify(verdicts(persistence.TaskVerdictSourceJudge, 0, 60, 10)), persistence.TaskVerdictSourceJudge)
	if row.Pass != 50 || row.Fail != 0 || row.State != StateSaturated {
		t.Fatalf("want 50 pass, 0 fail, saturated; got %+v", row)
	}
}

func TestClassify_AbstentionsTakeNoSlot_1062(t *testing.T) {
	in := verdicts(persistence.TaskVerdictSourceJudge, 0, 30, 5)
	for i := 0; i < 25; i++ { // newer than every decided verdict
		in = append(in, persistence.TaskVerdict{TaskID: fmt.Sprintf("abs-%d", i), ProjectID: "p", WorkflowID: "wf",
			Source: persistence.TaskVerdictSourceJudge, Verdict: persistence.TaskVerdictAbstain, RecordedAt: t0.Add(time.Hour + time.Duration(i)*time.Minute)})
	}
	row := onlyRow(t, Classify(in), persistence.TaskVerdictSourceJudge)
	if row.Pass+row.Fail != 30 || row.Abstain != 25 || row.State != StateInformative {
		t.Fatalf("want 30 decided, 25 abstain, informative; got %+v", row)
	}
}

func TestClassify_UnknownVerdictValuesAreSkippedAndCounted_1062(t *testing.T) {
	in := verdicts(persistence.TaskVerdictSourceJudge, 0, 30, 5)
	in = append(in, persistence.TaskVerdict{TaskID: "odd", ProjectID: "p", WorkflowID: "wf",
		Source: persistence.TaskVerdictSourceJudge, Verdict: "maybe", RecordedAt: t0})
	rows := Classify(in)
	row := onlyRow(t, rows, persistence.TaskVerdictSourceJudge)
	if row.Skipped != 1 || row.Pass+row.Fail != 30 {
		t.Fatalf("want 1 skipped and 30 decided, got %+v", row)
	}
}

// selfAgainst builds `shared` verdicts of the other source and the same tasks
// judged by the self source, which agrees on the first `agree` of them and
// flips the rest.
func selfAgainst(other string, shared, agree int) []persistence.TaskVerdict {
	peer := verdicts(other, 0, shared, shared/4)
	self := make([]persistence.TaskVerdict, 0, shared)
	for i, v := range peer {
		s := v
		s.Source = persistence.TaskVerdictSourceTester
		if i >= agree { // flip the verdict on the tasks past `agree`
			if s.Verdict == persistence.TaskVerdictPass {
				s.Verdict = persistence.TaskVerdictFail
			} else {
				s.Verdict = persistence.TaskVerdictPass
			}
		}
		self = append(self, s)
	}
	return append(peer, self...)
}

func TestClassify_DisagreementIsStrictlyAtOrBelowSeventyPercent_1062(t *testing.T) {
	cases := []struct {
		name          string
		shared, agree int
		wantDisagree  bool
	}{
		{"14 of 20 shared (70%) disagrees", 20, 14, true},
		{"15 of 20 shared (75%) does not", 20, 15, false},
		{"19 shared tasks are too few to compare", 19, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := selfAgainst(persistence.TaskVerdictSourceJudge, c.shared, c.agree)
			// Pad the self source to 40 decided with 10 extra fails so it is
			// informative on its own, whatever the shared slice holds.
			in = append(in, verdicts(persistence.TaskVerdictSourceTester, 500, 40-c.shared, 10)...)
			row := onlyRow(t, Classify(in), persistence.TaskVerdictSourceTester)
			if got := row.State == StateDisagrees; got != c.wantDisagree {
				t.Fatalf("disagrees = %v, want %v (%+v)", got, c.wantDisagree, row)
			}
		})
	}
}

func TestClassify_ComparedWithEveryMoreIndependentSource_1062(t *testing.T) {
	// The self source agrees fully with the human but on only 50% with the
	// peer: it disagrees, against the peer.
	judge := verdicts(persistence.TaskVerdictSourceJudge, 0, 30, 15)
	human := verdicts(persistence.TaskVerdictSourceRating, 0, 30, 0)
	self := verdicts(persistence.TaskVerdictSourceTester, 0, 30, 0)
	for i := range human {
		human[i].Verdict = persistence.TaskVerdictPass
	}
	// make the human informative on its own tasks too
	human = append(human, verdicts(persistence.TaskVerdictSourceRating, 100, 10, 10)...)
	in := append(append(judge, human...), self...)
	// self is all-pass on 30 tasks; add fails elsewhere so it is not saturated.
	in = append(in, verdicts(persistence.TaskVerdictSourceTester, 200, 10, 10)...)
	row := onlyRow(t, Classify(in), persistence.TaskVerdictSourceTester)
	if row.State != StateDisagrees || row.Against != persistence.TaskVerdictSourceJudge {
		t.Fatalf("want disagrees against judge, got %+v", row)
	}
}

func TestClassify_AHumanSourceIsNeverMarkedDisagrees_1062(t *testing.T) {
	in := selfAgainst(persistence.TaskVerdictSourceJudge, 30, 0)
	for i := range in {
		if in[i].Source == persistence.TaskVerdictSourceTester {
			in[i].Source = persistence.TaskVerdictSourceRating
		}
	}
	row := onlyRow(t, Classify(in), persistence.TaskVerdictSourceRating)
	if row.State == StateDisagrees {
		t.Fatalf("a human source has nothing more independent to disagree with: %+v", row)
	}
}

func TestClassify_GroupsByProjectAndWorkflow_1062(t *testing.T) {
	a := verdicts(persistence.TaskVerdictSourceJudge, 0, 30, 5)
	b := verdicts(persistence.TaskVerdictSourceJudge, 100, 30, 5)
	for i := range b {
		b[i].WorkflowID = ""
	}
	rows := Classify(append(a, b...))
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %+v", rows)
	}
	var none bool
	for _, r := range rows {
		none = none || r.WorkflowID == WorkflowNone
	}
	if !none {
		t.Fatalf("a task with no workflow is reported under %q: %+v", WorkflowNone, rows)
	}
}

func TestRowItem_HasTheFixedShape_1062(t *testing.T) {
	r := Row{ProjectID: "p", WorkflowID: "wf", Source: persistence.TaskVerdictSourceTester, State: StateDisagrees,
		Pass: 30, Fail: 10, Abstain: 2, Against: persistence.TaskVerdictSourceJudge, Agree: 14, Shared: 20}
	want := "p/wf tester disagrees pass=30 fail=10 abstain=2 agree=14/20 vs judge"
	if got := r.Item(); got != want {
		t.Fatalf("Item() = %q, want %q", got, want)
	}
	r2 := Row{ProjectID: "p", WorkflowID: "wf", Source: persistence.TaskVerdictSourceJudge, State: StateSaturated, Pass: 261}
	if got, want := r2.Item(), "p/wf judge saturated pass=261 fail=0 abstain=0"; got != want {
		t.Fatalf("Item() = %q, want %q", got, want)
	}
}

func TestClassify_ASourceThatAgreesWithThePeerCanStillDisagreeWithAPerson_1062(t *testing.T) {
	// Self and judge agree on all 30 tasks; the person rated every one of
	// them the other way. The self source disagrees, against the rating,
	// and so does the judge.
	judge := verdicts(persistence.TaskVerdictSourceJudge, 0, 30, 10)
	self := verdicts(persistence.TaskVerdictSourceTester, 0, 30, 10)
	human := verdicts(persistence.TaskVerdictSourceRating, 0, 30, 20)
	rows := Classify(append(append(judge, self...), human...))
	for _, src := range []string{persistence.TaskVerdictSourceTester, persistence.TaskVerdictSourceJudge} {
		row := onlyRow(t, rows, src)
		if row.State != StateDisagrees || row.Against != persistence.TaskVerdictSourceRating {
			t.Fatalf("%s: want disagrees against rating, got %+v", src, row)
		}
	}
}
