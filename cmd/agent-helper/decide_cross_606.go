package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"vornik.io/vornik/internal/decide"
)

// decideCross is the cross_test decider (collaborative-steps design §2.6,
// GitHub #606): each candidate's implementation runs against every other
// candidate's tests, and the winner is the implementation its peers' tests
// agree with most. It never needs a test the project or the operator wrote.
//
// Runs, in this order, each in a fresh copy of the base:
//   - vacuity: base + j's test files; a suite that passes there is vacuous;
//   - self: j's whole candidate; a suite failing there is self_failing;
//   - cross (i, j), i != j, j admitted: j's whole candidate with i's non-test
//     files on top (i's deletions delete), so j's helpers stay and the code
//     under test is i's.
//
// A host stall past max_total leaves the remaining runs not_run, in that
// order, and the record says so.
func decideCross(spec DecideSpec) (decide.Decision, []byte, error) {
	d := decide.Decision{Mode: decide.ModeCrossTest, BaseCommit: spec.BaseCommit, Command: spec.Command}
	work, err := os.MkdirTemp("", "decide-cross-")
	if err != nil {
		return d, nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	baseTar := filepath.Join(work, "base.tar")
	if out, err := exec.Command("git", "-C", spec.Repo, "archive", "-o", baseTar, spec.BaseCommit).CombinedOutput(); err != nil {
		return d, nil, fmt.Errorf("decide: cannot read base commit %s: %v: %s", spec.BaseCommit, err, out)
	}
	if refused, err := refuseBaseWithTests(spec, &d); refused || err != nil {
		return d, nil, err
	}
	c := &crossRun{spec: spec, d: &d, work: work, baseTar: baseTar,
		deadline: time.Now().Add(time.Duration(spec.MaxTotalSec) * time.Second)}
	c.prepare()
	c.vacuity()
	c.self()
	c.cross()
	w := decide.ChooseCross(d.Candidates, d.Matrix)
	if w < 0 {
		d.NoWinnerReason = decide.NoWinnerReason(d.Candidates)
		return d, nil, nil
	}
	d.Winner = d.Candidates[w].Branch
	return d, c.patches[w], nil
}

// refuseBaseWithTests is v1's scope (operator, 2026-12-12; design §2.6
// item 1; #1091 extends it): only a base without tests.
func refuseBaseWithTests(spec DecideSpec, d *decide.Decision) (bool, error) {
	ls, err := exec.Command("git", "-C", spec.Repo, "ls-tree", "-r", "--name-only", spec.BaseCommit).Output()
	if err != nil {
		return false, fmt.Errorf("decide: cannot list base commit %s: %v", spec.BaseCommit, err)
	}
	found := decide.BaseTestFiles(strings.Split(strings.TrimSpace(string(ls)), "\n"), spec.Tests)
	if len(found) == 0 {
		return false, nil
	}
	d.Result = decide.ResultBaseHasTests
	if len(found) > 20 {
		found = append(found[:20], "…")
	}
	d.NoWinnerReason = "cross_test v1 runs only on a base without tests; the base has: " + strings.Join(found, ", ")
	return true, nil
}

// crossRun holds one cross_test decision's state.
type crossRun struct {
	spec     DecideSpec
	d        *decide.Decision
	work     string
	baseTar  string
	deadline time.Time
	patches  [][]byte
	trees    []string // base + candidate i's whole patch; "" when it does not apply
	changes  [][]decide.Change
	runs     int
}

// prepare reads, splits and applies each candidate, and sets the suites
// that are excluded before any run (tampered, not_applied, no_tests).
func (c *crossRun) prepare() {
	n := len(c.spec.Candidates)
	c.patches, c.trees, c.changes = make([][]byte, n), make([]string, n), make([][]decide.Change, n)
	c.d.Candidates = make([]decide.Outcome, n)
	c.d.Vacuity = make([]string, n)
	c.d.Matrix = make([][]string, n)
	for i := range c.d.Matrix {
		c.d.Matrix[i] = make([]string, n)
		for j := range c.d.Matrix[i] {
			c.d.Matrix[i][j] = decide.CellExcluded
		}
	}
	for i, cand := range c.spec.Candidates {
		c.prepareOne(i, cand)
	}
}

func (c *crossRun) prepareOne(i int, cand DecideCandidate) {
	o := &c.d.Candidates[i]
	o.Branch, o.Model = cand.Branch, cand.Model
	patch, overCap := readCandidatePatch(cand.Path)
	if overCap {
		o.Ineligible, o.Suite = patchOverCapNote, decide.SuiteNotApplied
		return
	}
	c.patches[i] = patch
	if len(bytes.TrimSpace(patch)) == 0 {
		o.Ineligible, o.Suite = "no candidate", decide.SuiteNoTests
		return
	}
	c.changes[i] = decide.PatchChanges(patch)
	o.ChangedLines = decide.ChangedLines(patch)
	o.ImplFiles, o.TestFiles = decide.SplitPatch(c.changes[i], c.spec.Tests)
	o.Ineligible = decide.CrossEligibility(c.changes[i], c.spec.Tests, c.spec.Protected, c.spec.Command)
	if decide.SuiteExcludedBy(o.Ineligible) {
		o.Suite = decide.SuiteTampered
	}
	dir := filepath.Join(c.work, fmt.Sprintf("cand%d", i+1))
	pf := filepath.Join(c.work, fmt.Sprintf("cand%d.patch", i+1))
	if untar(c.baseTar, dir) != nil || os.WriteFile(pf, patch, 0o600) != nil {
		o.Ineligible, o.Suite = "setup failed", decide.SuiteNotApplied
		return
	}
	apply := exec.Command("git", "apply", "--whitespace=nowarn", pf)
	apply.Dir = dir
	if out, err := apply.CombinedOutput(); err != nil {
		o.OutputTail = tail(out)
		o.Ineligible, o.Suite = "the patch does not apply to the base", decide.SuiteNotApplied
		return
	}
	o.Applied = true
	c.trees[i] = dir
	// A suite already excluded (tampered) keeps that state; review b091 M1.
	if o.Suite == "" && len(o.TestFiles) == 0 {
		o.Suite = decide.SuiteNoTests
	}
}

// runIn builds a fresh tree from the base, lets build shape it, and runs
// the command there. A setup error is not a test result: it is recorded as
// such, so a host problem cannot pass for a candidate's failure (review
// b091 L1).
func (c *crossRun) runIn(build func(dir string) error) string {
	if time.Now().After(c.deadline) {
		c.d.OrderNote = "max_total was reached; the runs not reached were the later ones (vacuity, then self, then cross in branch order)"
		return decide.CellNotRun
	}
	c.runs++
	dir := filepath.Join(c.work, fmt.Sprintf("run%d", c.runs))
	if untar(c.baseTar, dir) != nil || build(dir) != nil {
		return decide.CellSetupFailed
	}
	exit, passed, _, _ := runCommand(dir, c.spec, c.deadline)
	_ = os.RemoveAll(dir)
	switch {
	case passed:
		return decide.CellPass
	case exit == "timeout":
		return decide.CellTimeout
	default:
		return decide.CellFail
	}
}

// open reports whether candidate j's suite is still to be classified: a
// non-empty Suite already excludes it (tampered, not_applied, no_tests).
func (c *crossRun) open(j int) bool { return c.trees[j] != "" && c.d.Candidates[j].Suite == "" }

// vacuity runs each open suite on the base plus its own test files.
func (c *crossRun) vacuity() {
	for j := range c.d.Candidates {
		if !c.open(j) {
			continue
		}
		files := c.d.Candidates[j].TestFiles
		c.d.Vacuity[j] = c.runIn(func(dir string) error { return copyFiles(c.trees[j], dir, files) })
		if c.d.Vacuity[j] == decide.CellPass {
			c.d.Candidates[j].Suite = decide.SuiteVacuous
		}
	}
}

// self runs each still-open suite on its own candidate.
func (c *crossRun) self() {
	for j := range c.d.Candidates {
		if !c.open(j) {
			continue
		}
		if c.d.Vacuity[j] == decide.CellNotRun {
			c.d.Matrix[j][j] = decide.CellNotRun
			continue
		}
		c.d.Matrix[j][j] = c.runIn(func(dir string) error { return copyTree(c.trees[j], dir) })
		switch c.d.Matrix[j][j] {
		case decide.CellPass:
			c.d.Candidates[j].Suite = decide.SuiteAdmitted
		case decide.CellNotRun:
		default:
			c.d.Candidates[j].Suite = decide.SuiteSelfFailing
		}
	}
}

// cross runs each eligible implementation i against each admitted suite j.
func (c *crossRun) cross() {
	for i, oi := range c.d.Candidates {
		if c.trees[i] == "" || oi.Ineligible != "" {
			continue
		}
		for j, oj := range c.d.Candidates {
			if i == j || oj.Suite != decide.SuiteAdmitted {
				continue
			}
			c.d.Matrix[i][j] = c.runIn(func(dir string) error {
				if err := copyTree(c.trees[j], dir); err != nil {
					return err
				}
				return overlayImpl(c.trees[i], dir, c.changes[i], c.spec.Tests)
			})
		}
	}
}

// copyFiles copies the named files from src to dst, creating directories.
func copyFiles(src, dst string, files []string) error {
	for _, f := range files {
		if err := copyOne(filepath.Join(src, f), filepath.Join(dst, f)); err != nil {
			return err
		}
	}
	return nil
}

// copyTree makes dst an exact copy of src's files (dst already holds the
// base, which src was built from).
func copyTree(src, dst string) error {
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		if !info.Mode().IsRegular() {
			return nil // symlinks and devices are not test inputs here
		}
		return copyOne(p, target)
	})
}

// overlayImpl puts i's version of every non-test file i changed into dst;
// a non-test file i deleted is deleted.
func overlayImpl(srcI, dst string, changes []decide.Change, tests []string) error {
	impl, _ := decide.SplitPatch(changes, tests)
	if err := copyFiles(srcI, dst, impl); err != nil {
		return err
	}
	for _, c := range changes {
		if c.Deleted && !c.Quoted {
			if _, testFiles := decide.SplitPatch([]decide.Change{{Path: c.Path}}, tests); len(testFiles) == 0 {
				_ = os.Remove(filepath.Join(dst, c.Path))
			}
		}
	}
	return nil
}

func copyOne(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
