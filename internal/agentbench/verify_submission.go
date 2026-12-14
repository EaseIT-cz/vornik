package agentbench

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// verify_submission.go is `bench agent verify-submission`'s checks (GitHub
// #1001, public agent benchmark design §2.4 and §8.5). The grader and the
// image lookup are injected, so the checks are pure and testable; the CLI
// wires in the run's own grader and a digest pull.

// SubmissionMeta is a submission's submission.json.
type SubmissionMeta struct {
	Model         string  `json:"model"`
	EndpointKind  string  `json:"endpoint_kind"`
	MaxTokens     int     `json:"max_tokens"`
	Temperature   float64 `json:"temperature"`
	AgentImage    string  `json:"agent_image"`
	AttemptedRuns int     `json:"attempted_runs"`
	Notes         string  `json:"notes,omitempty"`
}

// VerifyInput is everything one verification reads.
type VerifyInput struct {
	Journals    []Journal       // one arm's journals
	PreReg      PreRegistration // prereg.json
	Tasks       []TaskSpec      // the published task set, attachments resolved
	Meta        SubmissionMeta
	EvidenceDir string // the submission's evidence/ directory
	// Regrade grades one repeat: tree holds the task's seed and the evidence
	// files at the target path. It is the run's own grader in the CLI.
	Regrade func(ctx context.Context, spec TaskSpec, tree string) AcceptanceOutcome
	// ImageID pulls ref by digest and returns its image id; nil means no
	// pull was asked for, and the verdict is "not verified".
	ImageID func(ctx context.Context, ref string) (string, error)
	// IsPublished reports whether a task-set digest is published; nil reads
	// the embedded cut-dates file (CutDate). A test seam.
	IsPublished func(digest string) bool
}

// VerifyCheck is one check's line in the report.
type VerifyCheck struct {
	Name    string
	OK      bool
	Reasons []string
}

// VerifyReport is a verification's result and its denominators.
type VerifyReport struct {
	Verdict           string // checked, refused or not verified
	Checks            []VerifyCheck
	Examined          int // task repeats in the journals
	Regraded          int // task repeats re-graded
	NotGradedByDesign int // repeats of tasks the set gives no suite
	PipelineFailed    int // repeats that produced no package, not re-graded
}

// Verdicts.
const (
	VerdictChecked     = "checked"
	VerdictRefused     = "refused"
	VerdictNotVerified = "not verified"
)

// digestRef is a whole image reference by digest: it starts with a
// lowercase letter or digit, so an untrusted submission's value can never
// reach podman as a flag (security review 2026-12-04).
var digestRef = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*@sha256:[0-9a-f]{64}$`)

// ValidImageRef reports whether ref is a reference by digest the verifier
// will pass to podman.
func ValidImageRef(ref string) bool { return digestRef.MatchString(ref) }

// VerifySubmission runs checks 1 to 6 (design §8.5) and decides the verdict.
func VerifySubmission(ctx context.Context, in VerifyInput) VerifyReport {
	rep := VerifyReport{}
	add := func(name string, reasons []string) {
		rep.Checks = append(rep.Checks, VerifyCheck{Name: name, OK: len(reasons) == 0, Reasons: reasons})
	}
	if len(in.Journals) == 0 {
		add("journals", []string{"the submission holds no journal"})
		rep.Verdict = VerdictRefused
		return rep
	}
	merged, err := MergeJournals(in.Journals...)
	if err != nil {
		add("journals", []string{"the journals are not one run: " + err.Error()})
		rep.Verdict = VerdictRefused
		return rep
	}
	rep.Examined = len(merged.TaskRuns)

	notVerified := false
	add("1 versions and image", checkVersions(ctx, in, &notVerified))
	add("2 published set and pre-registration", checkPublished(in))
	add("3 scoreboard", nil) // computed from the journals; nothing submitted is read
	var regrade, evidence []string
	if ValidImageRef(in.Meta.AgentImage) {
		regrade, evidence = checkRegradeAndEvidence(ctx, in, merged, &rep)
	} else {
		// An image reference that is not a plain digest reference never
		// reaches the grader's podman command.
		regrade = []string{"not run: the agent image reference is not valid (check 1)"}
	}
	add("4 re-grade", regrade)
	add("5 completeness", checkComplete(in, merged))
	add("6 evidence", evidence)
	if in.Meta.AttemptedRuns < 1 {
		add("attempted runs", []string{"submission.json declares no attempted run (attempted_runs must be at least 1)"})
	}

	rep.Verdict = VerdictChecked
	for _, c := range rep.Checks {
		if !c.OK {
			rep.Verdict = VerdictRefused
			return rep
		}
	}
	if notVerified {
		rep.Verdict = VerdictNotVerified
	}
	return rep
}

func checkVersions(ctx context.Context, in VerifyInput, notVerified *bool) []string {
	var out []string
	for _, j := range in.Journals {
		if v := j.Manifest.Arm.HarnessVersion; v != HarnessVersion {
			out = append(out, fmt.Sprintf("run %s was made by harness version %q; this verifier recognises %q", j.Manifest.RunID, v, HarnessVersion))
		}
		if !HarnessBuildTrustworthy(j.Manifest.HarnessBuild) {
			out = append(out, fmt.Sprintf("run %s was scored by build %q, which is not a commit", j.Manifest.RunID, j.Manifest.HarnessBuild))
		}
	}
	if recorded := recordedModels(in.Journals); len(recorded) > 0 && !recorded[in.Meta.Model] {
		// The model on the results row comes from submission.json; it must be
		// one the run recorded (GitHub #1022).
		out = append(out, fmt.Sprintf("submission.json names model %q, which no journal recorded", in.Meta.Model))
	}
	if !digestRef.MatchString(in.Meta.AgentImage) {
		out = append(out, fmt.Sprintf("agent_image %q is not a reference by digest (…@sha256:<64 hex>)", in.Meta.AgentImage))
		return out
	}
	if in.ImageID == nil {
		*notVerified = true
		return out
	}
	id, err := in.ImageID(ctx, in.Meta.AgentImage)
	if err != nil {
		return append(out, fmt.Sprintf("the agent image could not be pulled by digest: %v", err))
	}
	seen := false
	for _, j := range in.Journals {
		for _, ids := range j.Manifest.Arm.AgentImages {
			for _, one := range strings.Split(ids, ",") {
				if strings.TrimSpace(one) == id {
					seen = true
				}
			}
		}
	}
	if !seen {
		out = append(out, fmt.Sprintf("the pulled image's id %s is not the agent image the journals observed", id))
	}
	return out
}

func checkPublished(in VerifyInput) []string {
	var out []string
	digest, err := DigestTasks(in.Tasks)
	if err != nil {
		return []string{"the task set does not digest: " + err.Error()}
	}
	published := in.IsPublished
	if published == nil {
		published = func(d string) bool { _, ok := CutDate(d); return ok }
	}
	if !published(digest) {
		out = append(out, "the task set is not a published set (no cut date for its digest)")
	}
	preHash, err := in.PreReg.Hash()
	if err != nil {
		return append(out, "prereg.json does not hash: "+err.Error())
	}
	for _, j := range in.Journals {
		if j.Manifest.Arm.TaskSetSHA256 != digest {
			out = append(out, fmt.Sprintf("run %s ran task set %s, not the given set %s", j.Manifest.RunID, short12(j.Manifest.Arm.TaskSetSHA256), short12(digest)))
		}
		if j.Manifest.PreRegistrationHash != preHash {
			out = append(out, fmt.Sprintf("run %s was run under a different pre-registration than prereg.json (edited after the run?)", j.Manifest.RunID))
		}
	}
	return out
}

func short12(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// maxRepeats bounds a pre-registered repeat count, so a submitted value
// cannot make the completeness check run out of memory or time (review
// 2f13 F5).
const maxRepeats = 100

func checkComplete(in VerifyInput, merged Journal) []string {
	if in.PreReg.Repeats <= 0 {
		return []string{"the pre-registration states no repeat count, so completeness cannot be checked"}
	}
	if in.PreReg.Repeats > maxRepeats {
		return []string{fmt.Sprintf("the pre-registration states %d repeats; the verifier checks at most %d, so completeness is refused", in.PreReg.Repeats, maxRepeats)}
	}
	count := map[string]map[int]int{}
	for _, run := range merged.TaskRuns {
		if count[run.TaskID] == nil {
			count[run.TaskID] = map[int]int{}
		}
		count[run.TaskID][run.Repeat]++
	}
	var out []string
	known := map[string]bool{}
	for _, t := range in.Tasks {
		known[t.ID] = true
		for r := 1; r <= in.PreReg.Repeats; r++ {
			switch n := count[t.ID][r]; {
			case n == 0:
				out = append(out, fmt.Sprintf("task %s repeat %d is missing", t.ID, r))
			case n > 1:
				out = append(out, fmt.Sprintf("task %s repeat %d appears %d times", t.ID, r, n))
			}
		}
		for r := range count[t.ID] {
			if r < 1 || r > in.PreReg.Repeats {
				out = append(out, fmt.Sprintf("task %s has repeat %d beyond the %d pre-registered", t.ID, r, in.PreReg.Repeats))
			}
		}
	}
	for id := range count {
		if !known[id] {
			out = append(out, fmt.Sprintf("task %s is not in the task set", id))
		}
	}
	sort.Strings(out)
	return out
}

// checkRegradeAndEvidence re-grades every repeat of a task the set gives a
// suite (check 4) and compares the evidence with the journal (check 6).
func checkRegradeAndEvidence(ctx context.Context, in VerifyInput, merged Journal, rep *VerifyReport) (regrade, evidence []string) {
	byID := map[string]TaskSpec{}
	for _, t := range in.Tasks {
		byID[t.ID] = t
		if t.Acceptance != "" && t.Seed == "" {
			regrade = append(regrade, fmt.Sprintf("task %s is graded but has no seed: not re-gradable from evidence", t.ID))
		}
	}
	if len(regrade) > 0 {
		return regrade, nil
	}
	for _, run := range merged.TaskRuns {
		spec, ok := byID[run.TaskID]
		if !ok {
			continue // check 5 reports it
		}
		if spec.Acceptance == "" {
			rep.NotGradedByDesign++
			continue
		}
		r, e := verifyRepeat(ctx, in, spec, run, rep)
		if r != "" {
			regrade = append(regrade, r)
		}
		if e != "" {
			evidence = append(evidence, e)
		}
	}
	return regrade, evidence
}

// verifyRepeat checks one repeat of a graded task: its outcome is one a
// re-grade can reproduce, its evidence matches the journal, and the re-grade
// gives the journaled outcome. It returns a check 4 reason, a check 6
// reason, or neither.
func verifyRepeat(ctx context.Context, in VerifyInput, spec TaskSpec, run TaskRun, rep *VerifyReport) (regrade, evidence string) {
	at := fmt.Sprintf("task %s repeat %d", run.TaskID, run.Repeat)
	if run.Acceptance == nil {
		return at + ": no acceptance outcome on a graded task; re-run it", ""
	}
	switch run.Acceptance.Outcome {
	case AcceptanceNotGraded, AcceptanceError:
		return fmt.Sprintf("%s: journaled %s on a graded task; re-run it", at, run.Acceptance.Outcome), ""
	case AcceptancePipelineFailed:
		// Not re-graded: no package reached HEAD, and pipeline_failed counts
		// as a failure in every score, so journaling a repeat this way can
		// only understate the model (review 2f13 F2).
		rep.PipelineFailed++
		if len(run.ProducedSHA256) > 0 {
			return "", at + ": pipeline_failed but files are listed as produced"
		}
		return "", ""
	}
	if run.Acceptance.Outcome == AcceptancePassed && len(run.ProducedSHA256) == 0 {
		// A pass with nothing produced would re-grade the seed alone (review
		// 2f13 F6).
		return "", at + ": journaled passed with no produced file"
	}
	if run.EvidenceIncomplete {
		return "", at + ": evidence incomplete (" + orNone(run.EvidenceError) + ")"
	}
	dir := filepath.Join(in.EvidenceDir, fmt.Sprintf("%s-r%d", run.TaskID, run.Repeat))
	got, err := HashProduced(dir, 1<<62)
	if err != nil {
		return "", fmt.Sprintf("%s: evidence unreadable: %v", at, err)
	}
	if len(got.NonRegular) > 0 {
		// 4a writes regular files only, so a symlink or other entry in the
		// evidence was not made by the harness; refusing it means nothing
		// sits outside what is hashed and checked below (review 0fd2 F8).
		return "", fmt.Sprintf("%s: evidence holds %s, which is not a regular file", at, got.NonRegular[0])
	}
	if bad := gitPath(got.Hashes); bad != "" {
		// A .git path in the evidence could plant a hook the re-grade's git
		// commit would run on the host (review 2f13 F1).
		return "", fmt.Sprintf("%s: evidence holds %s, a git path; refused", at, bad)
	}
	if diff := diffHashes(run.ProducedSHA256, got.Hashes); diff != "" {
		return "", at + ": " + diff
	}
	tree, err := os.MkdirTemp("", "vornik-verify-")
	if err != nil {
		return at + ": " + err.Error(), ""
	}
	defer func() { _ = os.RemoveAll(tree) }()
	outcome, err := regradeOne(ctx, in, spec, dir, tree)
	if err != nil {
		return at + ": " + err.Error(), ""
	}
	rep.Regraded++
	if outcome != run.Acceptance.Outcome {
		return fmt.Sprintf("%s: journaled %s, re-graded %s", at, run.Acceptance.Outcome, outcome), ""
	}
	return "", ""
}

func orNone(s string) string {
	if s == "" {
		return "no reason recorded"
	}
	return s
}

// regradeOne copies the task's seed and the evidence into tree at the target
// path (never the submission itself) and grades it.
func regradeOne(ctx context.Context, in VerifyInput, spec TaskSpec, evidenceDir, tree string) (AcceptanceOutcome, error) {
	if len(spec.Targets) != 1 {
		return "", fmt.Errorf("task has %d targets; re-grade needs one", len(spec.Targets))
	}
	rel := filepath.Clean(spec.Targets[0])
	if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		// The target comes from the published task set, not the submission;
		// the guard makes that trust explicit (GitHub #1022).
		return "", fmt.Errorf("task target %q is outside the re-grade tree", spec.Targets[0])
	}
	target := filepath.Join(tree, rel)
	seed, err := spec.SeedDir()
	if err != nil {
		return "", err
	}
	if err := copyRegularTree(seed, target); err != nil {
		return "", fmt.Errorf("copy seed: %w", err)
	}
	if err := copyRegularTree(evidenceDir, target); err != nil {
		return "", fmt.Errorf("copy evidence: %w", err)
	}
	return in.Regrade(ctx, spec, tree), nil
}

// copyRegularTree copies regular files under src into dst, overwriting; anything
// else is skipped (evidence holds regular files only).
func copyRegularTree(src, dst string) error {
	if src == "" {
		return nil
	}
	return filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		return copyFileStreamed(p, out)
	})
}

// copyFileStreamed copies one regular file without holding it in memory, so a
// large evidence file costs no more than a small one (GitHub #1022).
func copyFileStreamed(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // src is under the evidence or seed tree the caller walks
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644) //nolint:gosec // dst is under the caller's temp tree
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// diffHashes reports the first difference between journaled and found
// evidence: a differing hash, a listed file missing, an unlisted file.
func diffHashes(want, got map[string]string) string {
	var keys []string
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		g, ok := got[k]
		if !ok {
			return fmt.Sprintf("evidence lacks %s, which the journal lists", k)
		}
		if g != want[k] {
			return fmt.Sprintf("evidence %s does not match the journal's hash", k)
		}
	}
	var extra []string
	for k := range got {
		if _, ok := want[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		return fmt.Sprintf("evidence holds %s, which the journal does not list", extra[0])
	}
	return ""
}

// gitPath returns the first evidence path with a .git element, or "".
func gitPath(hashes map[string]string) string {
	var keys []string
	for k := range hashes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, el := range strings.Split(k, "/") {
			if strings.EqualFold(el, ".git") {
				return k
			}
		}
	}
	return ""
}

// recordedModels are the models the journals recorded: each arm's per-role
// models and its pinned model.
func recordedModels(js []Journal) map[string]bool {
	out := map[string]bool{}
	for _, j := range js {
		for _, m := range j.Manifest.Arm.Models {
			if m != "" {
				out[m] = true
			}
		}
		if j.Manifest.PinnedModel != "" {
			out[j.Manifest.PinnedModel] = true
		}
	}
	return out
}
