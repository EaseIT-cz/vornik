package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"vornik.io/vornik/internal/decide"
)

// decide (collaborative-steps design §2.2, GitHub #606): the no-model decide
// step. For each candidate, in branch order: refuse it if it touches a
// protected path; unpack the base commit into a fresh directory; apply the
// patch; run the command with a timeout. Then choose the winner and write
// decision.json, plus the winner's patch under the candidate name.

// DecideSpec is the decide step's input, written by the executor.
type DecideSpec struct {
	Repo          string            `json:"repo"`        // the project checkout (read only)
	BaseCommit    string            `json:"base_commit"` // recorded at fan-out
	Command       string            `json:"command"`
	TimeoutSec    int               `json:"timeout_s"`
	MaxTotalSec   int               `json:"max_total_s"`
	Protected     []string          `json:"protected"`
	CandidateName string            `json:"candidate_name"`
	OutDir        string            `json:"out_dir"`
	Candidates    []DecideCandidate `json:"candidates"`
	// Mode is "" (command mode) or "cross_test" (design §2.6); Tests are
	// the globs that make a changed file a test file in cross_test.
	Mode  string   `json:"mode,omitempty"`
	Tests []string `json:"tests,omitempty"`
}

// DecideCandidate is one branch's patch.
type DecideCandidate struct {
	Branch string `json:"branch"`
	Model  string `json:"model,omitempty"`
	Path   string `json:"path"` // the staged patch file; "" when the branch sent none
}

func runDecide(specPath string) error {
	raw, err := os.ReadFile(specPath)
	if err != nil {
		return err
	}
	var spec DecideSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return fmt.Errorf("decide spec: %w", err)
	}
	d, winnerPatch, err := decideAll(spec)
	if err != nil {
		return err
	}
	// With no winner, the losing patches are saved first, so the first
	// record already names them (#1070, review c915).
	if winnerPatch == nil {
		saveLosingPatches(spec, &d)
	}
	// Written once before applying, so a crash in the commit still leaves
	// the record; rewritten with the result below.
	out, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return fmt.Errorf("decision record: %w", err)
	}
	if err := os.WriteFile(filepath.Join(spec.OutDir, "decision.json"), out, 0o644); err != nil {
		return err
	}
	if winnerPatch != nil {
		if err := os.WriteFile(filepath.Join(spec.OutDir, filepath.Base(spec.CandidateName)), winnerPatch, 0o644); err != nil {
			return err
		}
		d.Result, d.CommitError = applyWinner(spec, d, winnerPatch)
	} else if d.Result == "" {
		d.Result = decide.ResultNoPassing
	}
	if out, err = json.MarshalIndent(d, "", "  "); err != nil {
		return fmt.Errorf("decision record: %w", err)
	}
	return os.WriteFile(filepath.Join(spec.OutDir, "decision.json"), out, 0o644)
}

// applyWinner applies the winner's patch to this task's worktree (the repo),
// to its files only (design §2.2a, corrected 2026-12-12). Every agent
// container mounts the project's main .git read-only, so in a worktree the
// decider can take no index lock and make no commit; the host's merge-back
// commits the change (autoCommitLeftoverChanges, git add -A, new files
// included), together with whatever later steps change. A patch that fails
// git apply's check changes nothing. The decision record names the winner and
// its model.
func applyWinner(spec DecideSpec, d decide.Decision, patch []byte) (string, string) {
	pf, err := os.CreateTemp("", "winner-*.patch")
	if err != nil {
		return decide.ResultCommitFailed, err.Error()
	}
	defer func() { _ = os.Remove(pf.Name()) }()
	_, _ = pf.Write(patch)
	_ = pf.Close()
	git := func(args ...string) ([]byte, error) {
		cmd := exec.Command("git", append([]string{"-C", spec.Repo}, args...)...)
		return cmd.CombinedOutput()
	}
	if len(decide.ChangedFiles(patch)) == 0 {
		return decide.ResultWinnerNotApplicable, "the winning patch names no files"
	}
	// Already applied by an earlier try of this step: nothing to do.
	if _, err := git("apply", "-R", "--check", pf.Name()); err == nil {
		return decide.ResultWinner, ""
	}
	// The winner is applied only to a clean tree, so nothing uncommitted from
	// before the decide step is mixed into it.
	if st, err := git("status", "--porcelain"); err != nil || len(bytes.TrimSpace(st)) > 0 {
		return decide.ResultCommitFailed, "the task's worktree is not clean, so the winner was not applied: " + tail(st)
	}
	if out, err := git("apply", "--whitespace=nowarn", pf.Name()); err != nil {
		return decide.ResultWinnerNotApplicable, tail(out)
	}
	return decide.ResultWinner, ""
}

func decideAll(spec DecideSpec) (decide.Decision, []byte, error) {
	if spec.Mode == decide.ModeCrossTest {
		return decideCross(spec)
	}
	d := decide.Decision{Mode: "tests", BaseCommit: spec.BaseCommit, Command: spec.Command}
	work, err := os.MkdirTemp("", "decide-")
	if err != nil {
		return d, nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	baseTar := filepath.Join(work, "base.tar")
	if out, err := exec.Command("git", "-C", spec.Repo, "archive", "-o", baseTar, spec.BaseCommit).CombinedOutput(); err != nil {
		return d, nil, fmt.Errorf("decide: cannot read base commit %s: %v: %s", spec.BaseCommit, err, out)
	}
	deadline := time.Now().Add(time.Duration(spec.MaxTotalSec) * time.Second)
	patches := make([][]byte, len(spec.Candidates))
	for i, c := range spec.Candidates {
		o := decide.Outcome{Branch: c.Branch, Model: c.Model}
		if time.Now().After(deadline) {
			o.NotRun = true
			d.OrderNote = "max_total was reached; the candidates not run were the later branches"
			d.Candidates = append(d.Candidates, o)
			continue
		}
		patch, overCap := readCandidatePatch(c.Path)
		if overCap {
			o.Exit = patchOverCapNote
			d.Candidates = append(d.Candidates, o)
			continue
		}
		patches[i] = patch
		o.ChangedLines = decide.ChangedLines(patch)
		if f, bad := decide.Tampered(decide.ChangedFiles(patch), spec.Protected, spec.Command); bad {
			o.Tampered, o.TamperedFile = true, f
			d.Candidates = append(d.Candidates, o)
			continue
		}
		runCandidate(&o, spec, work, baseTar, i, patch, deadline)
		d.Candidates = append(d.Candidates, o)
	}
	if w := decide.Choose(d.Candidates); w >= 0 {
		d.Winner = d.Candidates[w].Branch
		return d, patches[w], nil
	}
	return d, nil, nil
}

func runCandidate(o *decide.Outcome, spec DecideSpec, work, baseTar string, i int, patch []byte, deadline time.Time) {
	dir := filepath.Join(work, fmt.Sprintf("c%d", i+1))
	if err := untar(baseTar, dir); err != nil {
		o.Exit = "setup: " + err.Error()
		return
	}
	if len(bytes.TrimSpace(patch)) == 0 {
		o.Exit = "no candidate"
		return
	}
	pf := filepath.Join(work, fmt.Sprintf("c%d.patch", i+1))
	if err := os.WriteFile(pf, patch, 0o600); err != nil {
		o.Exit = "setup: " + err.Error()
		return
	}
	apply := exec.Command("git", "apply", "--whitespace=nowarn", pf)
	apply.Dir = dir
	if out, err := apply.CombinedOutput(); err != nil {
		o.OutputTail = tail(out)
		return
	}
	o.Applied = true
	o.Exit, o.Passed, o.OutputTail, o.DurationMS = runCommand(dir, spec, deadline)
}

// runCommand runs the spec's command in dir, bounded by the per-candidate
// timeout and the step deadline, and reports its exit ("0", a code,
// "timeout"), whether it passed, the output's tail and the duration. Shared
// by both modes, so they run commands the same way.
func runCommand(dir string, spec DecideSpec, deadline time.Time) (exit string, passed bool, outTail string, ms int64) {
	timeout := time.Duration(spec.TimeoutSec) * time.Second
	if left := time.Until(deadline); left < timeout {
		timeout = left
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", spec.Command)
	cmd.Dir = dir
	cmd.Env = candidateEnv(os.Environ())
	// The command's children (a test runner's workers, a stray sleep) must
	// die with it: kill the whole process group on timeout, and stop waiting
	// on their pipes shortly after.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	start := time.Now()
	out, err := cmd.CombinedOutput()
	ms = time.Since(start).Milliseconds()
	// Whatever the command left running (a test server, a stray daemon)
	// dies before the next run starts.
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	outTail = tail(out)
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return "timeout", false, outTail, ms
	case err == nil:
		return "0", true, outTail, ms
	default:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return fmt.Sprint(ee.ExitCode()), false, outTail, ms
		}
		return err.Error(), false, outTail, ms
	}
}

func tail(b []byte) string {
	if len(b) > decide.OutputTailBytes {
		b = b[len(b)-decide.OutputTailBytes:]
	}
	return strings.ToValidUTF8(string(b), "?")
}

// untar extracts a git archive, refusing any entry that would leave dst.
func untar(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(h.Name, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if d := filepath.Dir(h.Name); d != "." {
				if err := root.MkdirAll(d, 0o755); err != nil {
					return err
				}
			}
			w, err := root.OpenFile(h.Name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, os.FileMode(h.Mode)&0o755|0o600)
			if err != nil {
				return err
			}
			_, cerr := io.Copy(w, tr)
			_ = w.Close()
			if cerr != nil {
				return cerr
			}
		}
	}
}

// candidateEnvAllowed are the variables a candidate's test command keeps: a
// candidate is model-written code, so it gets what a test run needs and
// nothing else (the container's own environment is already allowlisted by
// the executor; this repeats the rule inside it).
var candidateEnvAllowed = map[string]bool{"PATH": true, "HOME": true, "TMPDIR": true, "LANG": true, "LC_ALL": true, "TZ": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "GOPATH": true, "GOMODCACHE": true, "GOCACHE": true, "GOFLAGS": true,
	"GOPROXY": true, "GONOSUMDB": true, "GOPRIVATE": true, "GOTOOLCHAIN": true, "NODE_PATH": true, "NPM_CONFIG_CACHE": true,
	"PYTHONPATH": true, "PIP_CACHE_DIR": true, "CARGO_HOME": true, "RUSTUP_HOME": true}

func candidateEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && candidateEnvAllowed[k] {
			out = append(out, kv)
		}
	}
	return out
}

// decidePatchReadCap bounds a candidate's patch read by the decider
// (GitHub #1108 item 3); a larger patch is not run.
const decidePatchReadCap = 4 << 20

// patchOverCapNote is the record's reason for a patch over the read cap.
var patchOverCapNote = fmt.Sprintf("the patch is over the %d-byte cap, so it was not run", decidePatchReadCap)

// readCandidatePatch reads at most decidePatchReadCap bytes of a candidate's
// patch. overCap is true when the file is larger; a missing or unreadable
// file reads as empty, as before (no candidate).
func readCandidatePatch(path string) (patch []byte, overCap bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, decidePatchReadCap+1))
	if err != nil {
		return nil, false
	}
	if len(b) > decidePatchReadCap {
		return nil, true
	}
	return b, false
}

// candidatePatchCap bounds a losing candidate's patch saved for escalation.
const candidatePatchCap = 256 << 10

var unsafeNameChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// saveLosingPatches copies each candidate's patch beside decision.json as
// candidate-<branch>.patch when no candidate passed, so an escalation step
// can see what was tried (collaborative-steps design §2.5, #1070). A patch
// over the cap is not copied; PatchSaved records which were.
func saveLosingPatches(spec DecideSpec, d *decide.Decision) {
	used := map[string]bool{}
	byBranch := map[string]int{}
	for i, o := range d.Candidates {
		byBranch[o.Branch] = i
	}
	for i, c := range spec.Candidates {
		j, ok := byBranch[c.Branch]
		if c.Path == "" || !ok {
			continue
		}
		saved := false
		if patch, err := os.ReadFile(c.Path); err == nil && len(patch) <= candidatePatchCap {
			name := strings.Trim(unsafeNameChars.ReplaceAllString(c.Branch, "-"), ".-")
			if name == "" {
				name = fmt.Sprintf("branch-%d", i+1)
			}
			// Two branch ids can reduce to one name: the later gets a suffix.
			file := "candidate-" + name + ".patch"
			for n := 2; used[file]; n++ {
				file = fmt.Sprintf("candidate-%s-%d.patch", name, n)
			}
			if os.WriteFile(filepath.Join(spec.OutDir, file), patch, 0o644) == nil {
				saved, used[file] = true, true
				d.Candidates[j].PatchFile = file
			}
		}
		d.Candidates[j].PatchSaved = &saved
	}
}
