package cli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbench"
)

// bench agent reproduction draw|compare and bench agent results-table
// (GitHub #1002, public agent benchmark design §9.2 C to E, §9.5). A
// submission lives in the public repo; its result files live in a results
// directory in this repo, which only maintainers commit to.

const (
	submissionsStart = "<!-- submissions:start -->"
	submissionsEnd   = "<!-- submissions:end -->"
)

// githubLogin is GitHub's login shape: letters and digits, single inner
// hyphens, at most 39 characters. A login becomes part of a file name, so it
// is checked, never trusted (review 5ba8 F10).
var githubLogin = regexp.MustCompile(`^[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*$`)

func validLogin(s string) bool { return len(s) <= 39 && githubLogin.MatchString(s) }

var (
	reproTasksPath  string
	reproBy         string
	reproJournals   []string
	reproReproducer string
	reproResults    string
	resultsRoot     string
	resultsInto     string
)

var benchAgentReproductionCmd = &cobra.Command{
	Use:   "reproduction",
	Short: "Draw a checked submission's reproduction sample, or compare a reproduction with it",
}

var benchAgentReproductionDrawCmd = &cobra.Command{
	Use:   "draw <submission-dir>",
	Short: "Draw the reproduction sample of a checked submission (seed from crypto/rand) into <results>/reproduction.json",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if !validLogin(reproBy) {
			return fmt.Errorf("--drawn-by must be a GitHub login, or ci")
		}
		tasks, err := loadTaskSet(reproTasksPath)
		if err != nil {
			return err
		}
		digest, err := agentbench.DigestTasks(tasks)
		if err != nil {
			return err
		}
		if err := drawReproduction(args[0], reproResults, tasks, digest, reproBy); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s\n", filepath.Join(reproResults, agentbench.ReproductionFile))
		return nil
	},
}

var benchAgentReproductionCompareCmd = &cobra.Command{
	Use:   "compare <submission-dir>",
	Short: "Compare a reproduction's journals with a checked submission on its sample; writes <results>/reproductions/<login>-<date>.json",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if !validLogin(reproBy) {
			return fmt.Errorf("--compared-by must be a GitHub login, or ci")
		}
		if err := compareReproduction(args[0], reproResults, reproJournals, reproReproducer, reproBy); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "wrote the comparison under", filepath.Join(reproResults, agentbench.ReproductionsDir))
		return nil
	},
}

var benchAgentResultsTableCmd = &cobra.Command{
	Use:   "results-table <submissions-root>",
	Short: "Print the results table of every submission under a root, with results from --results, or write it into a page between its markers",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		rows, err := loadResultsRows(args[0], resultsRoot)
		if err != nil {
			return err
		}
		table := agentbench.RenderResultsTable(rows)
		if resultsInto != "" {
			return writeTableInto(resultsInto, table)
		}
		_, _ = fmt.Fprint(cmd.OutOrStdout(), table)
		return nil
	},
}

func init() {
	d := benchAgentReproductionDrawCmd.Flags()
	d.StringVar(&reproTasksPath, "tasks", "", "the published task set the submission ran (required)")
	d.StringVar(&reproBy, "drawn-by", "", "who drew it: a maintainer's GitHub login, or ci (required)")
	d.StringVar(&reproResults, "results", "", "the submission's results directory in this repo (required)")
	_ = benchAgentReproductionDrawCmd.MarkFlagRequired("tasks")
	_ = benchAgentReproductionDrawCmd.MarkFlagRequired("results")
	c := benchAgentReproductionCompareCmd.Flags()
	c.StringSliceVar(&reproJournals, "journals", nil, "the reproduction's journal files (required)")
	c.StringVar(&reproReproducer, "reproducer", "", "the GitHub login that opened the reproduction's pull request (required)")
	c.StringVar(&reproBy, "compared-by", "", "who ran the comparison: a maintainer's GitHub login, or ci (required)")
	c.StringVar(&reproResults, "results", "", "the submission's results directory in this repo (required)")
	_ = benchAgentReproductionCompareCmd.MarkFlagRequired("journals")
	_ = benchAgentReproductionCompareCmd.MarkFlagRequired("results")
	t := benchAgentResultsTableCmd.Flags()
	t.StringVar(&resultsRoot, "results", "", "the root of the results directories in this repo, one per submission (required)")
	t.StringVar(&resultsInto, "into", "", "write the table into this page between "+submissionsStart+" and "+submissionsEnd)
	_ = benchAgentResultsTableCmd.MarkFlagRequired("results")
	benchAgentReproductionCmd.AddCommand(benchAgentReproductionDrawCmd, benchAgentReproductionCompareCmd)
	benchAgentCmd.AddCommand(benchAgentReproductionCmd, benchAgentResultsTableCmd)
}

// checkedVerification reads the results directory's verification.json and
// refuses unless it is checked and the submission is unchanged since.
func checkedVerification(subDir, resultsDir string) (agentbench.Verification, error) {
	var v agentbench.Verification
	if err := readRegularJSON(filepath.Join(resultsDir, agentbench.VerificationFile), &v); err != nil || v.Verdict != agentbench.VerdictChecked {
		return v, fmt.Errorf("the submission is not checked: run verify-submission --write --results first")
	}
	tree, err := agentbench.SubmissionTreeHash(subDir)
	if err != nil {
		return v, err
	}
	if tree != v.TreeSHA256 {
		return v, fmt.Errorf("the submission has changed since its verification; verify it again")
	}
	return v, nil
}

func drawReproduction(subDir, resultsDir string, tasks []agentbench.TaskSpec, digest, by string) error {
	v, err := checkedVerification(subDir, resultsDir)
	if err != nil {
		return err
	}
	if digest != v.TaskSetSHA256 {
		return fmt.Errorf("the given task set is not the one the submission ran")
	}
	var seed [32]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return err
	}
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	return writeJSONNew(filepath.Join(resultsDir, agentbench.ReproductionFile), agentbench.ReproductionDraw{
		Seed: hex.EncodeToString(seed[:]), TaskIDs: ids, Sample: agentbench.DrawSample(ids, seed),
		DrawnBy: by, DrawnOn: today(), TreeSHA256: v.TreeSHA256})
}

func compareReproduction(subDir, resultsDir string, journalFiles []string, reproducer, by string) error {
	if !validLogin(reproducer) {
		return fmt.Errorf("--reproducer must be a GitHub login")
	}
	v, err := checkedVerification(subDir, resultsDir)
	if err != nil {
		return err
	}
	var draw agentbench.ReproductionDraw
	if err := readRegularJSON(filepath.Join(resultsDir, agentbench.ReproductionFile), &draw); err != nil {
		return fmt.Errorf("no reproduction sample drawn: run reproduction draw first")
	}
	if err := agentbench.CheckDraw(draw); err != nil {
		return fmt.Errorf("%s: %w", agentbench.ReproductionFile, err)
	}
	sub, err := loadSubmission(subDir)
	if err != nil {
		return err
	}
	orig, err := agentbench.MergeJournals(sub.journals...)
	if err != nil {
		return err
	}
	var rj []agentbench.Journal
	for _, f := range journalFiles {
		j, err := loadJournal(f)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		rj = append(rj, j)
	}
	repro, err := agentbench.MergeJournals(rj...)
	if err != nil {
		return err
	}
	on := today()
	res := agentbench.CompareReproduction(agentbench.ReproductionInput{Original: orig, Reproduction: repro, Sample: draw.Sample,
		Submitter: v.Submitter, Reproducer: reproducer, Hosted: sub.meta.EndpointKind == "hosted",
		DrawnOn: draw.DrawnOn, ComparedOn: on})
	name := fmt.Sprintf("%s-%s.json", strings.ToLower(reproducer), on)
	return writeJSONNew(filepath.Join(resultsDir, agentbench.ReproductionsDir, name), agentbench.ReproductionRecord{
		ReproductionResult: res, Reproducer: reproducer, ComparedBy: by, ComparedOn: on, TreeSHA256: v.TreeSHA256})
}

// loadResultsRows builds one row per submission directory under subRoot,
// reading its results from resultsRoot/<same name>. A missing results
// directory is unverified; an unreadable or malformed result file fails the
// build with its path (review 5ba8 F6), since only maintainers write them.
func loadResultsRows(subRoot, resultsRoot string) ([]agentbench.ResultsRow, error) {
	entries, err := os.ReadDir(subRoot)
	if err != nil {
		return nil, err
	}
	var rows []agentbench.ResultsRow
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		subDir, resDir := filepath.Join(subRoot, e.Name()), filepath.Join(resultsRoot, e.Name())
		var v *agentbench.Verification
		treeOK := false
		vPath := filepath.Join(resDir, agentbench.VerificationFile)
		if _, err := os.Lstat(vPath); err == nil {
			var got agentbench.Verification
			if err := readRegularJSON(vPath, &got); err != nil {
				return nil, fmt.Errorf("%s: %w", vPath, err)
			}
			v = &got
			tree, err := agentbench.SubmissionTreeHash(subDir)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", subDir, err)
			}
			treeOK = tree == got.TreeSHA256
		}
		var repros []agentbench.ReproductionRecord
		files, err := filepath.Glob(filepath.Join(resDir, agentbench.ReproductionsDir, "*.json"))
		if err != nil {
			return nil, err
		}
		sort.Strings(files)
		for _, f := range files {
			var r agentbench.ReproductionRecord
			if err := readRegularJSON(f, &r); err != nil {
				return nil, fmt.Errorf("%s: %w", f, err)
			}
			// A comparison of an earlier version of the submission does
			// not count.
			if v != nil && r.TreeSHA256 == v.TreeSHA256 {
				repros = append(repros, r)
			}
		}
		rows = append(rows, agentbench.BuildResultsRow(e.Name(), v, treeOK, repros))
	}
	return rows, nil
}

// firstNonRegular returns the first entry under dir that is neither a
// regular file nor a directory, or "".
func firstNonRegular(dir string) (string, error) {
	var bad string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			bad, _ = filepath.Rel(dir, p)
			return filepath.SkipAll
		}
		return nil
	})
	return bad, err
}

// readRegularJSON reads a JSON file only when it is a regular file, never
// through a symlink.
func readRegularJSON(p string, v any) error {
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", filepath.Base(p))
	}
	return readJSONFile(p, v)
}

// writeTableInto replaces what is between the page's markers.
func writeTableInto(page, table string) error {
	b, err := os.ReadFile(filepath.Clean(page))
	if err != nil {
		return err
	}
	s := string(b)
	i, j := strings.Index(s, submissionsStart), strings.Index(s, submissionsEnd)
	if i < 0 || j < i {
		return fmt.Errorf("%s has no %s ... %s markers", page, submissionsStart, submissionsEnd)
	}
	out := s[:i+len(submissionsStart)] + "\n" + table + s[j:]
	return os.WriteFile(filepath.Clean(page), []byte(out), 0o644) // #nosec G306 -- a public docs page
}

// writeJSONNew writes v to a file that must not exist yet: a result is
// recorded once, never overwritten.
func writeJSONNew(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G302 -- a public result file
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; a result is never overwritten", path)
		}
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func today() string { return time.Now().UTC().Format("2006-01-02") }
