package decide

import (
	"bufio"
	"bytes"
	"fmt"
	"path"
	"sort"
	"strings"
)

// cross_test mode (collaborative-steps design §2.6, GitHub #606): a decider
// that needs no oracle. Each candidate's implementation runs against every
// other candidate's tests; the winner is the implementation its peers' tests
// agree with most. These are the rules; the agent helper builds the trees
// and runs the commands.

// ModeCrossTest is decision.json's mode for the cross-testing decider.
const ModeCrossTest = "cross_test"

// ResultBaseHasTests is cross_test v1's refusal: the base already contains
// test files (design §2.6 item 1; #1091 extends it).
const ResultBaseHasTests = "base_has_tests"

// Suite states: what a candidate's own test suite is worth as evidence.
const (
	SuiteAdmitted    = "admitted"     // fails on the base, passes on its author's implementation
	SuiteVacuous     = "vacuous"      // passes on the base: tests nothing the task asked for
	SuiteSelfFailing = "self_failing" // fails on its own author's implementation
	SuiteNoTests     = "no_tests"     // the candidate added no test files
	SuiteNotApplied  = "not_applied"  // the candidate's patch did not apply: no suite to run
	// SuiteTampered: the candidate touched a protected file (a guard file,
	// a file the command names) or a quoted path. Its suite would run with
	// that file in place, so it is not evidence either.
	SuiteTampered = "tampered"
)

// SuiteExcludedBy reports whether a CrossEligibility reason also excludes
// the candidate's own suite as evidence. True for every reason except the
// one beginning "no implementation": a candidate whose patch adds only test
// files keeps its suite as evidence; every other reason (a quoted path, an
// edited or deleted test file, a protected file touched) excludes it too.
func SuiteExcludedBy(reason string) bool {
	return reason != "" && !strings.HasPrefix(reason, "no implementation")
}

// Matrix cells: the result of running suite j on implementation i.
const (
	CellPass     = "pass"
	CellFail     = "fail"
	CellTimeout  = "timeout"
	CellNotRun   = "not_run"
	CellExcluded = "excluded" // suite j is not admitted, or i is j's own row in a cross run
	// CellSetupFailed: the run's tree could not be built (a host problem),
	// so the cell is no evidence either way.
	CellSetupFailed = "setup_failed"
)

// Change is one changed path in a patch.
type Change struct {
	Path    string
	Added   bool
	Deleted bool
	// Quoted is a path git wrote in C-quoted form (non-ASCII or special
	// characters): it cannot be matched reliably, so Path holds the raw
	// header text.
	Quoted bool
}

// PatchChanges parses a unified diff into its changed paths, one entry per
// path (a rename gives a deleted old path and an added new one), sorted by
// path. It is the one patch parser; ChangedFiles projects it.
func PatchChanges(patch []byte) []Change {
	byPath := map[string]*Change{}
	get := func(p string) *Change {
		if c, ok := byPath[p]; ok {
			return c
		}
		c := &Change{Path: p}
		byPath[p] = c
		return c
	}
	var cur *Change
	sc := bufio.NewScanner(bytes.NewReader(patch))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			rest := strings.TrimPrefix(line, "diff --git ")
			if strings.HasPrefix(rest, `"`) || strings.Contains(rest, ` "b/`) {
				cur = get(rest)
				cur.Quoted = true
				continue
			}
			if !strings.HasPrefix(rest, "a/") {
				cur = nil
				continue
			}
			rest = strings.TrimPrefix(rest, "a/")
			if i := strings.Index(rest, " b/"); i >= 0 {
				// The new name is the path; a rename re-keys below.
				cur = get(rest[i+3:])
			} else {
				// An unparseable header: its mode lines must not attach to
				// the previous file (review b091 L2).
				cur = nil
			}
		case cur == nil:
			continue
		case strings.HasPrefix(line, "new file mode"):
			cur.Added = true
		case strings.HasPrefix(line, "deleted file mode"):
			cur.Deleted = true
		case strings.HasPrefix(line, "rename from "):
			old := strings.TrimPrefix(line, "rename from ")
			if strings.HasPrefix(old, `"`) {
				cur.Quoted = true
				continue
			}
			o := get(old)
			o.Deleted = true
		case strings.HasPrefix(line, "rename to "):
			nw := strings.TrimPrefix(line, "rename to ")
			if strings.HasPrefix(nw, `"`) {
				cur.Quoted = true
				continue
			}
			n := get(nw)
			n.Added = true
		case strings.HasPrefix(line, "--- /dev/null"):
			cur.Added = true
		case strings.HasPrefix(line, "+++ /dev/null"):
			cur.Deleted = true
		}
	}
	out := make([]Change, 0, len(byPath))
	for _, c := range byPath {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// SplitPatch divides the changes into implementation files and test files
// (those matching a tests glob), each sorted. Deleted paths are left out of
// both: there is nothing to overlay or run.
func SplitPatch(changes []Change, tests []string) (impl, testFiles []string) {
	for _, c := range changes {
		if c.Deleted || c.Quoted {
			continue
		}
		if matchAny(tests, c.Path) {
			testFiles = append(testFiles, c.Path)
		} else {
			impl = append(impl, c.Path)
		}
	}
	sort.Strings(impl)
	sort.Strings(testFiles)
	return impl, testFiles
}

// CrossEligibility returns "" when the candidate may win in cross_test, else
// the reason it may not: a quoted path; no implementation; an edited or
// deleted test file (unreachable in v1, where the base has no tests; kept
// for #1091); or a protected non-test file, the guard list or a file the
// command names.
func CrossEligibility(changes []Change, tests, protected []string, command string) string {
	implFiles := 0
	var nonTest []string
	for _, c := range changes {
		if c.Quoted {
			return "a changed path is quoted (non-ASCII or special characters) and cannot be matched: " + c.Path
		}
		if matchAny(tests, c.Path) {
			switch {
			case c.Deleted:
				return "deletes a test file: " + c.Path
			case !c.Added:
				return "edits a test file: " + c.Path
			}
			continue
		}
		if !c.Deleted {
			implFiles++
		}
		nonTest = append(nonTest, c.Path)
	}
	if implFiles == 0 {
		return "no implementation: the patch changes only test files"
	}
	if f, bad := Tampered(nonTest, protected, command); bad {
		return "touches a protected file: " + f
	}
	return ""
}

// BaseTestFiles lists the base's files that match a tests glob, sorted. v1
// of cross_test refuses a base where this is not empty (design §2.6 item 1).
func BaseTestFiles(paths, tests []string) []string {
	var out []string
	for _, p := range paths {
		if matchAny(tests, p) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func matchAny(globs []string, p string) bool {
	p = path.Clean(p)
	for _, g := range globs {
		if MatchGlob(g, p) {
			return true
		}
	}
	return false
}

// ChooseCross scores each candidate from the matrix (rows: implementation
// i; columns: suite j; the diagonal is the self run), stores Score,
// Available, Wins, Tie1 and FailsAllPeers on outs, and returns the winner's
// index, or -1. It reads only the matrix and runs nothing; only pass cells
// count.
//
// The rule (design §2.6 item 4, as built 2026-12-12):
//   - Score of Available: the admitted peer suites (j != i) i passes, of
//     those there are. A winner must pass at least one.
//   - Wins, the primary key: for every pair (i, k), compare the passes of i
//     and k on the admitted suites that neither wrote; the one with more
//     wins the pair. Scoring on peers' suites alone favours a candidate
//     whose own suite is not admitted: it has one more suite to pass. In a
//     pair both face the same suites, so writing good tests costs nothing,
//     and a hostile suite hurts both sides of every pair it judges equally.
//   - tie 1: the eligible peers whose implementations pass i's suite, when
//     it is admitted, else 0; then fewer changed lines; then the lower index.
func ChooseCross(outs []Outcome, matrix [][]string) int {
	x := crossMatrix{outs: outs, m: matrix}
	for i := range outs {
		x.scoreAgainstPeers(i)
		x.scoreOwnSuite(i)
	}
	x.pairwiseWins()
	best := -1
	for i := range outs {
		if !x.eligible(i) || outs[i].Score < 1 {
			continue
		}
		if best < 0 || better(outs[i], outs[best]) {
			best = i
		}
	}
	return best
}

// crossMatrix reads a cross_test matrix for ChooseCross.
type crossMatrix struct {
	outs []Outcome
	m    [][]string
}

func (x crossMatrix) cell(i, j int) string {
	if i < len(x.m) && j < len(x.m[i]) {
		return x.m[i][j]
	}
	return CellNotRun
}

func (x crossMatrix) admitted(j int) bool { return x.outs[j].Suite == SuiteAdmitted }

func (x crossMatrix) eligible(i int) bool {
	return x.outs[i].Ineligible == "" && !x.outs[i].Tampered
}

// scoreAgainstPeers sets Score and Available: the admitted peer suites i
// passes, of those there are.
func (x crossMatrix) scoreAgainstPeers(i int) {
	o := &x.outs[i]
	o.Score, o.Available, o.Wins = 0, 0, 0
	for j := range x.outs {
		if j == i || !x.admitted(j) {
			continue
		}
		o.Available++
		if x.cell(i, j) == CellPass {
			o.Score++
		}
	}
}

// scoreOwnSuite sets Tie1 (eligible peers passing i's admitted suite) and
// FailsAllPeers.
func (x crossMatrix) scoreOwnSuite(i int) {
	o := &x.outs[i]
	o.Tie1, o.FailsAllPeers = 0, false
	if !x.admitted(i) {
		return
	}
	peers, passed := 0, 0
	for k := range x.outs {
		if k == i || !x.eligible(k) {
			continue
		}
		switch x.cell(k, i) {
		case CellPass:
			peers++
			passed++
		case CellFail:
			peers++
		}
	}
	o.Tie1 = passed
	o.FailsAllPeers = peers > 0 && passed == 0
}

// pairwiseWins compares every pair of eligible candidates on the admitted
// suites neither wrote; the one passing more wins the pair.
func (x crossMatrix) pairwiseWins() {
	n := len(x.outs)
	for i := 0; i < n; i++ {
		for k := i + 1; k < n; k++ {
			if !x.eligible(i) || !x.eligible(k) {
				continue
			}
			pi, pk := x.passesExcept(i, i, k), x.passesExcept(k, i, k)
			switch {
			case pi > pk:
				x.outs[i].Wins++
			case pk > pi:
				x.outs[k].Wins++
			}
		}
	}
}

// passesExcept counts the admitted suites, other than a's and b's, that
// implementation r passes.
func (x crossMatrix) passesExcept(r, a, b int) int {
	n := 0
	for j := range x.outs {
		if j != a && j != b && x.admitted(j) && x.cell(r, j) == CellPass {
			n++
		}
	}
	return n
}

// better reports whether a beats b on pairwise wins, tie 1, then changed
// lines; an equal pair keeps the earlier candidate (the caller scans in
// order).
func better(a, b Outcome) bool {
	if a.Wins != b.Wins {
		return a.Wins > b.Wins
	}
	if a.Tie1 != b.Tie1 {
		return a.Tie1 > b.Tie1
	}
	return a.ChangedLines < b.ChangedLines
}

// NoWinnerReason explains a cross_test step that found no winner, counting
// each suite state, for example "no admitted peer test suite: 2 vacuous, 1
// no_tests".
func NoWinnerReason(outs []Outcome) string {
	counts := map[string]int{}
	admitted := 0
	for _, o := range outs {
		counts[o.Suite]++
		if o.Suite == SuiteAdmitted {
			admitted++
		}
	}
	if admitted > 0 {
		return "no eligible candidate passed any admitted peer test suite"
	}
	var parts []string
	for _, s := range []string{SuiteVacuous, SuiteSelfFailing, SuiteNoTests, SuiteNotApplied, SuiteTampered} {
		if counts[s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[s], s))
		}
	}
	return "no admitted peer test suite: " + strings.Join(parts, ", ")
}
