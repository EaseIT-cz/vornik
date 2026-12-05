package agentbench

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

// GitHub #1002 (public agent benchmark design §9.2 B, C and §9.4): the
// reproduction sample draw and the paired comparison.

func ids1002(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("t%03d", i)
	}
	return out
}

func TestDrawSampleSizeAndDeterminism1002(t *testing.T) {
	var a, b [32]byte
	a[0], b[0] = 1, 2
	for n, want := range map[int]int{10: 10, 19: 19, 20: 20, 21: 20, 100: 20, 137: 28} {
		got := DrawSample(ids1002(n), a)
		if len(got) != want {
			t.Errorf("%d tasks: sample %d, want %d", n, len(got), want)
		}
		seen := map[string]bool{}
		for _, id := range got {
			if seen[id] || !strings.HasPrefix(id, "t") {
				t.Fatalf("%d tasks: duplicate or foreign id %q", n, id)
			}
			seen[id] = true
		}
	}
	one, again, other := DrawSample(ids1002(137), a), DrawSample(ids1002(137), a), DrawSample(ids1002(137), b)
	if strings.Join(one, ",") != strings.Join(again, ",") {
		t.Fatal("the same seed must give the same sample")
	}
	if strings.Join(one, ",") == strings.Join(other, ",") {
		t.Fatal("two seeds gave the same sample")
	}
	// The input order does not matter: the ids are sorted first.
	rev := ids1002(137)
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	if strings.Join(DrawSample(rev, a), ",") != strings.Join(one, ",") {
		t.Fatal("the sample depends on the input order")
	}
}

func TestTQuantile1002(t *testing.T) {
	for df, want := range map[int]float64{4: 2.776, 9: 2.262, 19: 2.093, 29: 2.045, 31: 2.040, 99: 1.984} {
		if got := tQuantile975(df); math.Abs(got-want) > 0.003 {
			t.Errorf("t(0.975, %d) = %.4f, want %.3f", df, got, want)
		}
	}
}

// journal1002 is one run of the sample: rates[task] passes out of 2 repeats.
func journal1002(sample []string, passes func(i int) int, model, scaffold, set, started string) Journal {
	j := Journal{Manifest: RunManifest{Arm: ArmFields{Models: map[string]string{"coder": model},
		Scaffold: scaffold, TaskSetSHA256: set}, StartedOn: started}}
	for i, id := range sample {
		for r := 1; r <= 2; r++ {
			out := AcceptanceFailed
			if r <= passes(i) {
				out = AcceptancePassed
			}
			j.TaskRuns = append(j.TaskRuns, TaskRun{TaskID: id, Repeat: r, Acceptance: &AcceptanceResult{Outcome: out}})
		}
	}
	return j
}

func reproInput1002(orig, repro func(i int) int) ReproductionInput {
	s := ids1002(20)
	return ReproductionInput{
		Original:     journal1002(s, orig, "m", "swarm", "set", "2026-12-01"),
		Reproduction: journal1002(s, repro, "m", "swarm", "set", "2026-12-10"),
		Sample:       s, Submitter: "alice", Reproducer: "bob",
		DrawnOn: "2026-12-05", ComparedOn: "2026-12-11",
	}
}

func TestCompareReproductionVerdicts1002(t *testing.T) {
	alt := func(i int) int { return i % 3 } // 0, 1 or 2 of 2
	same := CompareReproduction(reproInput1002(alt, alt))
	if same.Verdict != ReproReproduced || !same.Counted || same.N != 20 || same.Lo != 0 || same.Hi != 0 {
		t.Fatalf("identical runs: %+v", same)
	}
	// Every task one pass lower: d = -0.5 everywhere, s = 0, interval excludes 0.
	lower := CompareReproduction(reproInput1002(func(int) int { return 2 }, func(int) int { return 1 }))
	if lower.Verdict != ReproNotReproduced || math.Abs(lower.Delta+0.5) > 1e-9 {
		t.Fatalf("shifted: %+v", lower)
	}
	// Wide: half the tasks +1, half -1 (d = ±0.5): contains 0, wider than 0.30.
	wide := CompareReproduction(reproInput1002(func(int) int { return 1 }, func(i int) int { return 2 * (i % 2) }))
	if wide.Verdict != ReproInconclusive || wide.Hi-wide.Lo <= 0.30 || wide.Lo > 0 || wide.Hi < 0 {
		t.Fatalf("wide: %+v", wide)
	}
	// Narrow, containing 0: one task differs by 0.5.
	narrow := CompareReproduction(reproInput1002(alt, func(i int) int {
		if i == 0 {
			return 1
		}
		return alt(i)
	}))
	if narrow.Verdict != ReproReproduced {
		t.Fatalf("narrow: %+v", narrow)
	}
}

func TestCompareReproductionCountingAndDates1002(t *testing.T) {
	two, one := func(int) int { return 2 }, func(int) int { return 1 }
	in := reproInput1002(two, two)
	in.Reproducer = "Alice" // GitHub logins are case-insensitive
	if r := CompareReproduction(in); r.Counted || r.Verdict != ReproReproduced || r.NotCountedReason == "" {
		t.Fatalf("self-reproduction must be shown but not counted: %+v", r)
	}
	for days, inconclusive := range map[int]bool{29: false, 30: false, 31: true} {
		in := reproInput1002(two, one)
		in.Hosted = true
		// The maintainer's comparison date decides, not the journal's own
		// (review 5ba8 F5).
		in.ComparedOn = addDays1002(t, "2026-12-01", days)
		r := CompareReproduction(in)
		if r.ModelMayHaveChanged != inconclusive || (inconclusive && r.Verdict != ReproInconclusive) || (!inconclusive && r.Verdict != ReproNotReproduced) {
			t.Errorf("hosted, %d days: %+v", days, r)
		}
	}
	open := reproInput1002(two, one)
	open.ComparedOn = "2027-03-01"
	if r := CompareReproduction(open); r.Verdict != ReproNotReproduced {
		t.Fatalf("open weights are never excused by time: %+v", r)
	}
}

func addDays1002(t *testing.T, day string, n int) string {
	t.Helper()
	d, err := parseDay(day)
	if err != nil {
		t.Fatal(err)
	}
	return d.AddDate(0, 0, n).Format("2006-01-02")
}

func TestCompareReproductionRefusals1002(t *testing.T) {
	two := func(int) int { return 2 }
	cases := map[string]struct {
		want   string
		mutate func(in *ReproductionInput)
	}{
		"missing task": {"lacks sample task", func(in *ReproductionInput) { in.Reproduction.TaskRuns = in.Reproduction.TaskRuns[2:] }},
		"extra task": {"outside the sample", func(in *ReproductionInput) {
			in.Reproduction.TaskRuns = append(in.Reproduction.TaskRuns, TaskRun{TaskID: "zzz", Repeat: 1, Acceptance: &AcceptanceResult{Outcome: AcceptancePassed}})
		}},
		"task set": {"task set", func(in *ReproductionInput) { in.Reproduction.Manifest.Arm.TaskSetSHA256 = "other" }},
		"model":    {"model", func(in *ReproductionInput) { in.Reproduction.Manifest.Arm.Models = map[string]string{"coder": "m2"} }},
		"scaffold": {"scaffold", func(in *ReproductionInput) { in.Reproduction.Manifest.Arm.Scaffold = "bare-pass1" }},
		"empty":    {"no sample", func(in *ReproductionInput) { in.Sample = nil }},
		// A journal dated before the draw cannot have run the sample.
		"before the draw": {"before its sample was drawn", func(in *ReproductionInput) { in.Reproduction.Manifest.StartedOn = "2026-12-04" }},
		"undated":         {"before its sample was drawn", func(in *ReproductionInput) { in.Reproduction.Manifest.StartedOn = "" }},
	}
	for name, c := range cases {
		in := reproInput1002(two, two)
		c.mutate(&in)
		r := CompareReproduction(in)
		if r.Verdict != ReproRefused || !strings.Contains(strings.Join(r.Reasons, "; "), c.want) {
			t.Errorf("%s: %+v", name, r)
		}
	}
}
