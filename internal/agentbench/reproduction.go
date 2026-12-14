package agentbench

import (
	"encoding/hex"
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"strings"
	"time"
)

// reproduction.go is the reproduction sample draw and the paired comparison
// (GitHub #1002, public agent benchmark design §2.4 and §9.2 B, C).

// Reproduction verdicts.
const (
	ReproReproduced    = "reproduced"
	ReproNotReproduced = "not reproduced"
	ReproInconclusive  = "inconclusive"
	ReproRefused       = "refused"
)

const (
	// minSample and sampleShare size a reproduction sample: 20 % of the
	// set, at least 20 tasks; a smaller set is taken whole.
	minSample   = 20
	sampleShare = 0.20
	// maxReproducedWidth: a reproduced interval contains zero and is
	// narrower than this (in pass rate, 0 to 1).
	maxReproducedWidth = 0.30
	// hostedDriftDays: a hosted model's not-reproduced run more than this
	// many days after the original is inconclusive, since the model may
	// have changed behind the same id.
	hostedDriftDays = 30
)

// DrawSample returns the reproduction sample for a set's task ids: sorted,
// shuffled by a ChaCha8 stream seeded with seed, the first k taken. The
// recorded seed reproduces the sample.
func DrawSample(taskIDs []string, seed [32]byte) []string {
	ids := append([]string(nil), taskIDs...)
	sort.Strings(ids)
	k := int(math.Ceil(sampleShare * float64(len(ids))))
	if k < minSample {
		k = minSample
	}
	if k > len(ids) {
		k = len(ids)
	}
	r := rand.New(rand.NewChaCha8(seed))
	r.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	out := ids[:k]
	sort.Strings(out)
	return out
}

// ReproductionInput is one reproduction to compare with its submission.
type ReproductionInput struct {
	Original     Journal // the submission's run, merged
	Reproduction Journal // the reproduction's run, merged
	Sample       []string
	Submitter    string // the submission's GitHub login
	Reproducer   string // the reproduction pull request's author
	Hosted       bool   // the submission's endpoint_kind is hosted
	DrawnOn      string // the sample's draw date (YYYY-MM-DD), maintainer-recorded
	ComparedOn   string // the comparison date, maintainer-recorded
}

// ReproductionResult is the comparison's verdict and its numbers.
type ReproductionResult struct {
	Verdict             string
	Reasons             []string // why it was refused
	Counted             bool
	NotCountedReason    string
	ModelMayHaveChanged bool
	N                   int
	Delta, Lo, Hi       float64 // reproduction minus original, in pass rate
	OriginalOn          string
	ReproducedOn        string
}

// CompareReproduction compares the reproduction with the original on the
// sample's tasks: per task, d = reproduction pass rate − original pass
// rate, and a paired t interval at 95 % over the tasks.
func CompareReproduction(in ReproductionInput) ReproductionResult {
	res := ReproductionResult{OriginalOn: in.Original.Manifest.StartedOn, ReproducedOn: in.ComparedOn}
	if reasons := reproductionRefusals(in); len(reasons) > 0 {
		res.Verdict, res.Reasons = ReproRefused, reasons
		return res
	}
	orig, repro := passRates(in.Original), passRates(in.Reproduction)
	d := make([]float64, 0, len(in.Sample))
	for _, id := range in.Sample {
		d = append(d, repro[id]-orig[id])
	}
	res.N = len(d)
	res.Delta, res.Lo, res.Hi = pairedInterval(d)
	switch {
	case res.Lo > 0 || res.Hi < 0:
		res.Verdict = ReproNotReproduced
	case res.Hi-res.Lo < maxReproducedWidth:
		res.Verdict = ReproReproduced
	default:
		res.Verdict = ReproInconclusive
	}
	if res.Verdict == ReproNotReproduced && in.Hosted && daysBetween(res.OriginalOn, res.ReproducedOn) > hostedDriftDays {
		res.Verdict, res.ModelMayHaveChanged = ReproInconclusive, true
	}
	res.Counted = true
	if strings.EqualFold(strings.TrimSpace(in.Submitter), strings.TrimSpace(in.Reproducer)) {
		res.Counted, res.NotCountedReason = false, "reproduced by the submitter's own identity"
	}
	return res
}

func reproductionRefusals(in ReproductionInput) []string {
	if len(in.Sample) == 0 {
		return []string{"no sample to compare on"}
	}
	var out []string
	// A run that started before the sample existed cannot have run it, and
	// a backdated journal cannot move a reproduction closer to the original
	// (review 5ba8 F5).
	if started := in.Reproduction.Manifest.StartedOn; in.DrawnOn != "" && (started == "" || started < in.DrawnOn) {
		out = append(out, fmt.Sprintf("the reproduction started on %q, before its sample was drawn on %s", started, in.DrawnOn))
	}
	o, r := in.Original.Manifest.Arm, in.Reproduction.Manifest.Arm
	if o.TaskSetSHA256 != r.TaskSetSHA256 {
		out = append(out, "the reproduction ran a different task set")
	}
	if o.Scaffold != r.Scaffold {
		out = append(out, fmt.Sprintf("the reproduction's scaffold %q is not the submission's %q", r.Scaffold, o.Scaffold))
	}
	if !sameModels(o.Models, r.Models) {
		out = append(out, "the reproduction's model is not the submission's")
	}
	inSample := map[string]bool{}
	for _, id := range in.Sample {
		inSample[id] = true
	}
	ran := passRates(in.Reproduction)
	for _, id := range in.Sample {
		if _, ok := ran[id]; !ok {
			out = append(out, "the reproduction lacks sample task "+id)
		}
		if _, ok := passRates(in.Original)[id]; !ok {
			out = append(out, "the submission lacks sample task "+id)
		}
	}
	var extra []string
	for id := range ran {
		if !inSample[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	for _, id := range extra {
		out = append(out, "the reproduction holds task "+id+", outside the sample")
	}
	return out
}

func sameModels(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// passRates is each task's share of graded-passed repeats in a journal.
func passRates(j Journal) map[string]float64 {
	passed, total := map[string]int{}, map[string]int{}
	for _, run := range j.TaskRuns {
		total[run.TaskID]++
		if run.Acceptance != nil && run.Acceptance.Outcome == AcceptancePassed {
			passed[run.TaskID]++
		}
	}
	out := make(map[string]float64, len(total))
	for id, n := range total {
		out[id] = float64(passed[id]) / float64(n)
	}
	return out
}

// pairedInterval is the mean of d and its 95 % t interval. One difference,
// or all equal, gives a zero-width interval at the mean.
func pairedInterval(d []float64) (mean, lo, hi float64) {
	n := float64(len(d))
	for _, x := range d {
		mean += x
	}
	mean /= n
	if len(d) < 2 {
		return mean, mean, mean
	}
	var ss float64
	for _, x := range d {
		ss += (x - mean) * (x - mean)
	}
	half := tQuantile975(len(d)-1) * math.Sqrt(ss/(n-1)) / math.Sqrt(n)
	return mean, mean - half, mean + half
}

// t975Table is Student's t at 0.975 for df 1 to 30 (standard tables). A set
// smaller than 20 tasks is reproduced whole, so df can be small, where the
// expansion below is too narrow (review 1212).
var t975Table = [...]float64{12.706, 4.303, 3.182, 2.776, 2.571, 2.447, 2.365, 2.306, 2.262, 2.228,
	2.201, 2.179, 2.160, 2.145, 2.131, 2.120, 2.110, 2.101, 2.093, 2.086,
	2.080, 2.074, 2.069, 2.064, 2.060, 2.056, 2.052, 2.048, 2.045, 2.042}

// tQuantile975 is Student's t at 0.975 with df degrees of freedom: the
// table for df 1 to 30, else the Cornish-Fisher expansion about
// z = 1.959964 (within 0.003 of the table there).
func tQuantile975(df int) float64 {
	if df >= 1 && df <= len(t975Table) {
		return t975Table[df-1]
	}
	const z = 1.959964
	v := float64(df)
	z3, z5 := z*z*z, z*z*z*z*z
	return z + (z3+z)/(4*v) + (5*z5+16*z3+3*z)/(96*v*v)
}

func parseDay(s string) (time.Time, error) { return time.Parse("2006-01-02", s) }

// daysBetween is b − a in days; an unreadable date gives 0, so the hosted
// drift rule never excuses a run on a date it cannot read.
func daysBetween(a, b string) int {
	ta, errA := parseDay(a)
	tb, errB := parseDay(b)
	if errA != nil || errB != nil {
		return 0
	}
	return int(tb.Sub(ta).Hours() / 24)
}

// CheckDraw reports whether a draw's sample follows from its seed and task
// ids, so a hand-edited sample cannot pass for a random one (GitHub #1022).
func CheckDraw(d ReproductionDraw) error {
	raw, err := hex.DecodeString(d.Seed)
	if err != nil || len(raw) != 32 {
		return fmt.Errorf("the draw's seed is not 32 bytes of hex")
	}
	if len(d.TaskIDs) == 0 {
		return fmt.Errorf("the draw records no task ids to re-derive its sample from")
	}
	var seed [32]byte
	copy(seed[:], raw)
	want := DrawSample(d.TaskIDs, seed)
	if len(want) != len(d.Sample) {
		return fmt.Errorf("the draw's sample does not follow from its seed")
	}
	for i := range want {
		if want[i] != d.Sample[i] {
			return fmt.Errorf("the draw's sample does not follow from its seed")
		}
	}
	return nil
}
