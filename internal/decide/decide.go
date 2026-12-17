// Package decide holds the rules of a decide step (collaborative-steps
// design https://docs.vornik.io §2.2,
// GitHub #606): which files a candidate patch changes, whether it touches
// protected test paths, how many lines it changes, and which candidate wins.
// It runs no process; the agent helper applies patches and runs the tests.
package decide

import (
	"bufio"
	"bytes"
	"path"
	"strings"
)

// Outcome is one candidate's record in decision.json.
type Outcome struct {
	Branch       string `json:"branch"`
	Model        string `json:"model,omitempty"`
	Applied      bool   `json:"applied"`
	Tampered     bool   `json:"tampered,omitempty"`
	TamperedFile string `json:"tampered_file,omitempty"`
	Passed       bool   `json:"passed"`
	Exit         string `json:"exit,omitempty"` // exit code, "timeout", or "" when not run
	NotRun       bool   `json:"not_run,omitempty"`
	DurationMS   int64  `json:"duration_ms,omitempty"`
	ChangedLines int    `json:"changed_lines"`
	OutputTail   string `json:"output_tail,omitempty"` // last 4 KB
	// PatchSaved says, when no candidate passed, whether this losing
	// candidate's patch was saved beside decision.json for an escalation
	// step (#1070); nil when the branch sent no patch or a winner exists.
	PatchSaved *bool `json:"patch_saved,omitempty"`
	// PatchFile is the saved file's name, when PatchSaved is true.
	PatchFile string `json:"patch_file,omitempty"`

	// cross_test mode only (design §2.6).
	ImplFiles  []string `json:"impl_files,omitempty"`
	TestFiles  []string `json:"test_files,omitempty"`
	Ineligible string   `json:"ineligible,omitempty"` // why it cannot win; "" when it can
	// Suite is what this candidate's own tests are worth as evidence:
	// admitted, vacuous, self_failing or no_tests.
	Suite         string `json:"suite,omitempty"`
	Score         int    `json:"score,omitempty"`     // admitted peer suites passed
	Available     int    `json:"available,omitempty"` // admitted peer suites it could pass
	Wins          int    `json:"wins,omitempty"`      // pairwise wins on suites neither candidate wrote
	Tie1          int    `json:"tie1,omitempty"`
	FailsAllPeers bool   `json:"fails_all_peers,omitempty"`
}

// Decision is decision.json.
type Decision struct {
	Mode       string    `json:"mode"` // "tests", "verifier" or "cross_test"
	BaseCommit string    `json:"base_commit,omitempty"`
	Command    string    `json:"command,omitempty"`
	Candidates []Outcome `json:"candidates"`
	Winner     string    `json:"winner,omitempty"` // branch id; "" = none passed
	OrderNote  string    `json:"order_note,omitempty"`
	// Result is winner, no_passing, winner_not_applicable or commit_failed.
	Result      string `json:"result"`
	CommitError string `json:"commit_error,omitempty"`
	// Matrix is cross_test's record: row i is candidate i's implementation,
	// column j candidate j's suite, the diagonal the self runs.
	Matrix [][]string `json:"matrix,omitempty"`
	// Vacuity holds each candidate's suite result on the bare base.
	Vacuity []string `json:"vacuity,omitempty"`
	// NoWinnerReason says why no candidate won, in cross_test.
	NoWinnerReason string `json:"no_winner_reason,omitempty"`
}

// The decide results (design §2.2, §2.2a).
const (
	ResultWinner              = "winner"
	ResultNoPassing           = "no_passing"
	ResultWinnerNotApplicable = "winner_not_applicable"
	ResultCommitFailed        = "commit_failed"
)

// OutputTailBytes bounds a candidate's stored output.
const OutputTailBytes = 4096

// ChangedFiles lists the paths a unified diff adds, edits, deletes or
// renames (both names of a rename), sorted and unique. It projects
// PatchChanges, the one patch parser; a quoted path keeps its raw header
// text, which Tampered refuses.
func ChangedFiles(patch []byte) []string {
	changes := PatchChanges(patch)
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		out = append(out, c.Path)
	}
	return out
}

// patchScanner splits patch into lines. Its longest line may be the whole
// patch, so no line ends the scan early: a stop at a long line used to hide
// every file after it from Tampered (GitHub #1108).
func patchScanner(patch []byte) *bufio.Scanner {
	sc := bufio.NewScanner(bytes.NewReader(patch))
	sc.Buffer(make([]byte, 0, 64*1024), max(64*1024, len(patch)+1))
	return sc
}

// ChangedLines counts added and removed lines, not the file headers.
func ChangedLines(patch []byte) int {
	n := 0
	sc := patchScanner(patch)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "--- ") {
			continue
		}
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
			n++
		}
	}
	return n
}

// Tampered reports the first changed file that matches a protected glob, or
// that the command names (design §2.2 step 0): adding, editing or deleting
// any of them refuses the candidate.
//
// The protected globs are the guard. The command rule is a backstop that
// sees only path-shaped words of the command text: a compound or indirect
// command (`make check`, `sh -c '...'`, `$(...)`, a script that runs other
// files) names nothing it can see, so a file such a command runs is
// protected only if a glob covers it (GitHub #1108 item 1).
func Tampered(files, protected []string, command string) (string, bool) {
	named := map[string]bool{}
	for _, tok := range strings.Fields(command) {
		tok = strings.Trim(tok, `"'`)
		// A flag or a package pattern (./...) names no file.
		// Only a token that looks like a path names a file: "test" in
		// "go test" is a word, "scripts/check.sh" is a file.
		if strings.HasPrefix(tok, "-") || strings.Contains(tok, "...") || !strings.ContainsAny(tok, "/.") {
			continue
		}
		named[strings.TrimPrefix(path.Clean(tok), "./")] = true
	}
	for _, f := range files {
		// A quoted path (git's C-quoting) cannot be matched against the
		// globs, so it is refused rather than let through.
		if strings.HasPrefix(f, `"`) {
			return f, true
		}
		if named[f] {
			return f, true
		}
		for _, g := range protected {
			if MatchGlob(g, f) {
				return f, true
			}
		}
	}
	return "", false
}

// MatchGlob matches a slash-separated path against a glob where "**" spans
// any number of segments (including none) and other segments use
// path.Match.
func MatchGlob(glob, name string) bool {
	return matchSegs(strings.Split(glob, "/"), strings.Split(name, "/"))
}

func matchSegs(g, n []string) bool {
	if len(g) == 0 {
		return len(n) == 0
	}
	if g[0] == "**" {
		for i := 0; i <= len(n); i++ {
			if matchSegs(g[1:], n[i:]) {
				return true
			}
		}
		return false
	}
	if len(n) == 0 {
		return false
	}
	ok, err := path.Match(g[0], n[0])
	return err == nil && ok && matchSegs(g[1:], n[1:])
}

// Choose returns the index of the winner: the passing candidate with the
// fewest changed lines, the lowest index on a tie (a stable key, so the same
// record always yields the same winner). -1 when none passed.
func Choose(outs []Outcome) int {
	best := -1
	for i, o := range outs {
		if !o.Passed || o.Tampered {
			continue
		}
		if best < 0 || o.ChangedLines < outs[best].ChangedLines {
			best = i
		}
	}
	return best
}
