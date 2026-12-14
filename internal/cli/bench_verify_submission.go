package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbench"
)

// bench agent verify-submission (GitHub #1001, public agent benchmark design
// §2.4 and §8.5): checks a community submission directory and prints a
// verdict, with an exit code per verdict.

// verdictUnchecked: over the size cap or past the time limit; nothing was
// found wrong, so it is never "refused" (design §8.5).
const verdictUnchecked = "unchecked"

var (
	verifyTasksPath string
	verifyPull      bool
	verifyMaxBytes  int64
	verifyTimeout   time.Duration
	verifyWrite     bool
	verifyBy        string
	verifySubmitter string
	verifyResults   string
)

var benchAgentVerifySubmissionCmd = &cobra.Command{
	Use:   "verify-submission <dir>",
	Short: "Check a benchmark submission: journals, pre-registration, evidence, and a re-grade of every graded repeat",
	Long: "Checks a submission directory (journals/*.json, prereg.json, evidence/, submission.json)\n" +
		"against the published task set named by --tasks: harness version and build, the agent\n" +
		"image by digest, the published set and the unedited pre-registration, a re-grade of every\n" +
		"graded repeat with the run's own grader, completeness against the pre-registered repeat\n" +
		"count, and the evidence's hashes. Exit 0 checked, 1 refused, 2 not verified (no --pull),\n" +
		"3 unchecked (over --max-bytes or past --timeout).",
	Args: cobra.ExactArgs(1),
	RunE: runVerifySubmission,
}

func init() {
	f := benchAgentVerifySubmissionCmd.Flags()
	f.StringVar(&verifyTasksPath, "tasks", "", "the published task set the submission ran (required)")
	f.BoolVar(&verifyPull, "pull", false, "pull the agent image by digest and check its id (CI always passes it)")
	f.Int64Var(&verifyMaxBytes, "max-bytes", 200<<20, "the largest submission checked; above it the verdict is unchecked")
	f.DurationVar(&verifyTimeout, "timeout", 4*time.Hour, "the longest a verification runs; past it the verdict is unchecked")
	f.BoolVar(&verifyWrite, "write", false, "write verification.json into --results (needs --verified-by and --submitter)")
	f.StringVar(&verifyResults, "results", "", "with --write: the submission's results directory in this repo, never the submission itself")
	f.StringVar(&verifyBy, "verified-by", "", "with --write: who ran this verification (a maintainer's GitHub login, or ci)")
	f.StringVar(&verifySubmitter, "submitter", "", "with --write: the GitHub login that opened the submission's pull request")
	_ = benchAgentVerifySubmissionCmd.MarkFlagRequired("tasks")
	benchAgentCmd.AddCommand(benchAgentVerifySubmissionCmd)
}

type submission struct {
	journals []agentbench.Journal
	preReg   agentbench.PreRegistration
	meta     agentbench.SubmissionMeta
	evidence string
}

func loadSubmission(dir string) (submission, error) {
	var sub submission
	if err := readJSONFile(filepath.Join(dir, "prereg.json"), &sub.preReg); err != nil {
		return sub, err
	}
	if err := readJSONFile(filepath.Join(dir, "submission.json"), &sub.meta); err != nil {
		return sub, err
	}
	files, err := filepath.Glob(filepath.Join(dir, "journals", "*.json"))
	if err != nil {
		return sub, err
	}
	for _, f := range files {
		j, err := loadJournal(f)
		if err != nil {
			return sub, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		sub.journals = append(sub.journals, j)
	}
	sub.evidence = filepath.Join(dir, "evidence")
	return sub, nil
}

func readJSONFile(p string, v any) error {
	b, err := os.ReadFile(filepath.Clean(p))
	if err != nil {
		return fmt.Errorf("submission: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("submission: %s: %w", filepath.Base(p), err)
	}
	return nil
}

// maxSubmissionEntries bounds the entries a submission may hold, so millions of
// empty files cannot make every later walk slow (GitHub #1022). A variable so
// a test can reach it.
var maxSubmissionEntries = 100000

// overSize measures the submission before anything reads it: over when its
// regular files hold more than limit bytes, or it holds more than
// maxSubmissionEntries entries.
func overSize(dir string, limit int64) (bool, int64, error) {
	var total int64
	entries := 0
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entries++; entries > maxSubmissionEntries {
			return errTooManyEntries
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	if errors.Is(err, errTooManyEntries) {
		return true, total, nil
	}
	return total > limit, total, err
}

var errTooManyEntries = errors.New("submission: too many entries")

func runVerifySubmission(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	if verifyWrite && (!validLogin(verifyBy) || !validLogin(verifySubmitter) || verifyResults == "") {
		return fmt.Errorf("--write needs --results, and --verified-by and --submitter, each a GitHub login")
	}
	if over, size, err := overSize(args[0], verifyMaxBytes); err != nil {
		return err
	} else if over {
		return reportVerification(out, agentbench.VerifyReport{Verdict: verdictUnchecked, Checks: []agentbench.VerifyCheck{{
			Name: "size", OK: true, Reasons: []string{fmt.Sprintf("%d bytes is over --max-bytes %d", size, verifyMaxBytes)}}}})
	}
	refuse := func(name, reason string) error {
		return reportVerification(out, agentbench.VerifyReport{Verdict: agentbench.VerdictRefused,
			Checks: []agentbench.VerifyCheck{{Name: name, Reasons: []string{reason}}}})
	}
	if bad, err := firstNonRegular(args[0]); err != nil {
		return refuse("submission", err.Error())
	} else if bad != "" {
		// A symlink could point the verifier at a file on the host it runs
		// on; a submission holds regular files and directories only.
		return refuse("submission", bad+" is not a regular file or directory")
	}
	sub, err := loadSubmission(args[0])
	if err != nil {
		return refuse("submission", err.Error()) // review 2f13 F9: a printed refusal, not a bare error
	}
	if !agentbench.ValidImageRef(sub.meta.AgentImage) {
		return reportVerification(out, agentbench.VerifyReport{Verdict: agentbench.VerdictRefused, Checks: []agentbench.VerifyCheck{{
			Name: "1 versions and image", Reasons: []string{fmt.Sprintf("agent_image %q is not a reference by digest (…@sha256:<64 hex>)", sub.meta.AgentImage)}}}})
	}
	tasks, err := loadTaskSet(verifyTasksPath)
	if err != nil {
		return refuse("task set", err.Error())
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), verifyTimeout)
	defer cancel()
	in := agentbench.VerifyInput{Journals: sub.journals, PreReg: sub.preReg, Tasks: tasks, Meta: sub.meta,
		EvidenceDir: sub.evidence, Regrade: regradeWithGrader(sub.meta.AgentImage)}
	if verifyPull {
		in.ImageID = pullImageID
	}
	rep := agentbench.VerifySubmission(ctx, in)
	if ctx.Err() == context.DeadlineExceeded {
		// The checks run so far are kept in the report; the verdict is
		// unchecked, never refused, since the run did not finish (review
		// 2f13 F7).
		rep.Checks = append(rep.Checks, agentbench.VerifyCheck{Name: "time", OK: true,
			Reasons: []string{"stopped by --timeout " + verifyTimeout.String()}})
		rep.Verdict = verdictUnchecked
	}
	if verifyWrite && rep.Verdict != verdictUnchecked {
		if err := writeVerification(args[0], verifyResults, sub, rep); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "wrote %s\n", filepath.Join(verifyResults, agentbench.VerificationFile))
	}
	return reportVerification(out, rep)
}

// writeVerification records, in the results directory, the verdict, who ran
// it, the tree it examined and the row's fields from the verified journals
// (design §9.2 D, §9.5).
func writeVerification(subDir, resultsDir string, sub submission, rep agentbench.VerifyReport) error {
	tree, err := agentbench.SubmissionTreeHash(subDir)
	if err != nil {
		return err
	}
	v := agentbench.Verification{Verdict: rep.Verdict, Checks: rep.Checks, Examined: rep.Examined, Regraded: rep.Regraded,
		NotGradedByDesign: rep.NotGradedByDesign, PipelineFailed: rep.PipelineFailed,
		VerifiedBy: verifyBy, VerifiedOn: time.Now().UTC().Format("2006-01-02"), VerifierBuild: agentbench.HarnessBuild(),
		TreeSHA256: tree, Submitter: verifySubmitter, Model: sub.meta.Model, EndpointKind: sub.meta.EndpointKind}
	merged, err := agentbench.MergeJournals(sub.journals...)
	if err != nil {
		// A row with empty fields would publish as if complete (review 1212).
		return fmt.Errorf("the journals do not merge, so the row's fields are unknown: %w", err)
	}
	m := merged.Manifest
	v.Scaffold, v.TaskSetSHA256, v.TaskSetCutDate, v.StartedOn, v.HarnessBuild = m.Arm.Scaffold, m.Arm.TaskSetSHA256, m.TaskSetCutDate, m.StartedOn, m.HarnessBuild
	return writeJSONNew(filepath.Join(resultsDir, agentbench.VerificationFile), v)
}

// regradeWithGrader grades a prepared tree with the run's own grader: the
// tree becomes a one-commit git workspace, which the grader exports.
func regradeWithGrader(image string) func(context.Context, agentbench.TaskSpec, string) agentbench.AcceptanceOutcome {
	return func(ctx context.Context, spec agentbench.TaskSpec, tree string) agentbench.AcceptanceOutcome {
		for _, argv := range [][]string{{"init", "-q"}, {"add", "-A"},
			{"-c", "user.name=verify", "-c", "user.email=verify@localhost", "commit", "-q", "-m", "evidence"}} {
			// No hooks, whatever the tree holds (review 2f13 F1).
			base := []string{"-C", tree, "-c", "core.hooksPath=/dev/null"}
			if _, err := execCombined(ctx, "git", append(base, argv...)...); err != nil {
				return agentbench.AcceptanceError // never equals a journaled outcome, so it refuses
			}
		}
		g := podmanGrader{workspace: tree, image: image, memoryLimit: oneSlotMemoryLimit()}
		return g.Grade(ctx, spec).Outcome
	}
}

// pullImageID pulls ref by digest (no tag fallback) and returns its image id.
func pullImageID(ctx context.Context, ref string) (string, error) {
	if !agentbench.ValidImageRef(ref) {
		return "", fmt.Errorf("refusing image reference %q", ref)
	}
	if out, err := execCombined(ctx, "podman", "pull", "--quiet", "--", ref); err != nil {
		return "", fmt.Errorf("podman pull %s: %w: %s", ref, err, strings.TrimSpace(string(out)))
	}
	out, err := execCombined(ctx, "podman", "image", "inspect", "--format", "{{.Id}}", "--", ref)
	if err != nil {
		return "", fmt.Errorf("podman image inspect %s: %w", ref, err)
	}
	id := strings.TrimSpace(string(out))
	if !strings.HasPrefix(id, "sha256:") {
		id = "sha256:" + id
	}
	return id, nil
}

// reportVerification prints every check and the denominators, then returns
// the verdict's exit code (0 checked, 1 refused, 2 not verified, 3 unchecked).
func reportVerification(w io.Writer, rep agentbench.VerifyReport) error {
	for _, c := range rep.Checks {
		state := "ok"
		if !c.OK {
			state = "REFUSED"
		}
		_, _ = fmt.Fprintf(w, "%-40s %s\n", c.Name, state)
		for _, r := range c.Reasons {
			_, _ = fmt.Fprintf(w, "    %s\n", r)
		}
	}
	_, _ = fmt.Fprintf(w, "task repeats: %d examined, %d re-graded, %d not graded by the set's design, %d pipeline_failed\n",
		rep.Examined, rep.Regraded, rep.NotGradedByDesign, rep.PipelineFailed)
	_, _ = fmt.Fprintf(w, "verdict: %s\n", rep.Verdict)
	switch rep.Verdict {
	case agentbench.VerdictChecked:
		return nil
	case agentbench.VerdictNotVerified:
		return &exitCodeError{code: 2}
	case verdictUnchecked:
		return &exitCodeError{code: 3}
	default:
		return &exitCodeError{code: 1}
	}
}
