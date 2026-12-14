package agentbench

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// results.go is a submission's recorded results and the results table
// (GitHub #1002, public agent benchmark design §9.2 D, E).

// Result files: only the verifier writes them, into a results directory in
// the private repo, never into the public submission (design §9.5).
const (
	VerificationFile = "verification.json"
	ReproductionFile = "reproduction.json"
	ReproductionsDir = "reproductions"
)

// LevelUnverified is a row with no checked verification.
const LevelUnverified = "unverified"

// Verification is verification.json: the verdict, who ran it, the tree it
// examined, and the row's fields, taken from the verified journals.
type Verification struct {
	Verdict           string        `json:"verdict"`
	Checks            []VerifyCheck `json:"checks"`
	Examined          int           `json:"examined"`
	Regraded          int           `json:"regraded"`
	NotGradedByDesign int           `json:"not_graded_by_design"`
	PipelineFailed    int           `json:"pipeline_failed"`
	VerifiedBy        string        `json:"verified_by"`
	VerifiedOn        string        `json:"verified_on"`
	VerifierBuild     string        `json:"verifier_build"`
	TreeSHA256        string        `json:"tree_sha256"`

	Submitter      string `json:"submitter"`
	Model          string `json:"model"`
	EndpointKind   string `json:"endpoint_kind"`
	Scaffold       string `json:"scaffold"`
	TaskSetSHA256  string `json:"task_set_sha256"`
	TaskSetCutDate string `json:"task_set_cut_date,omitempty"`
	StartedOn      string `json:"started_on"`
	HarnessBuild   string `json:"harness_build"`
}

// ReproductionDraw is reproduction.json.
type ReproductionDraw struct {
	Seed       string   `json:"seed"`     // hex, 32 bytes
	TaskIDs    []string `json:"task_ids"` // the ids the sample was drawn from (GitHub #1022)
	Sample     []string `json:"sample"`
	DrawnBy    string   `json:"drawn_by"`
	DrawnOn    string   `json:"drawn_on"`
	TreeSHA256 string   `json:"tree_sha256"`
}

// ReproductionRecord is one file under reproductions/.
type ReproductionRecord struct {
	ReproductionResult
	Reproducer string `json:"reproducer"`
	ComparedBy string `json:"compared_by"`
	ComparedOn string `json:"compared_on"`
	TreeSHA256 string `json:"tree_sha256"`
}

// SubmissionTreeHash hashes every entry under dir: each regular file's path
// and content hash, each symlink's path and target, and each other entry's
// path and type, sorted, so an edit, a rename, an added file or a
// retargeted link changes it.
func SubmissionTreeHash(dir string) (string, error) {
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		switch {
		case d.IsDir():
			return nil
		case d.Type().IsRegular():
			sum, err := fileSHA256(p)
			if err != nil {
				return err
			}
			lines = append(lines, filepath.ToSlash(rel)+"\x00"+sum)
		case d.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			lines = append(lines, filepath.ToSlash(rel)+"\x00symlink "+target)
		default:
			lines = append(lines, filepath.ToSlash(rel)+"\x00non-regular "+d.Type().String())
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		_, _ = io.WriteString(h, l+"\n")
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(filepath.Clean(p))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ResultsRow is one row of the results table.
type ResultsRow struct {
	ID           string
	Level        string
	Model        string
	Scaffold     string
	TaskSet      string
	CutDate      string
	BeganBefore  string // yes, no, or unknown
	HarnessBuild string
	Submitter    string
	VerifiedBy   string
	Reproduction string // the counted reproduction's numbers, and any not counted
	StartedOn    string
}

// BuildResultsRow decides one submission's row. v is nil without a
// verification.json; treeOK is false when the submission changed after it.
// The level is the newest counted, non-refused reproduction's verdict, else
// checked; a row that is not checked, or changed, is unverified and takes
// no reproduction's level.
func BuildResultsRow(id string, v *Verification, treeOK bool, repros []ReproductionRecord) ResultsRow {
	row := ResultsRow{ID: id, Level: LevelUnverified}
	if v == nil {
		return row
	}
	row.Model, row.Scaffold, row.Submitter, row.VerifiedBy = v.Model, v.Scaffold, v.Submitter, v.VerifiedBy
	row.TaskSet, row.CutDate, row.HarnessBuild, row.StartedOn = short12(v.TaskSetSHA256), v.TaskSetCutDate, short12(v.HarnessBuild), v.StartedOn
	row.BeganBefore = beganBefore(v.StartedOn, v.TaskSetCutDate)
	switch {
	case v.Verdict != VerdictChecked:
		row.Level = fmt.Sprintf("%s (%s)", LevelUnverified, v.Verdict)
		return row
	case !treeOK:
		row.Level = LevelUnverified + " (changed since verification)"
		return row
	}
	row.Level = VerdictChecked
	sorted := append([]ReproductionRecord(nil), repros...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].ComparedOn > sorted[j].ComparedOn })
	var notes []string
	levelSet := false
	for _, r := range sorted {
		if r.Verdict == ReproRefused {
			continue
		}
		if !r.Counted {
			notes = append(notes, fmt.Sprintf("%s by %s, not counted (%s)", r.Verdict, r.Reproducer, r.NotCountedReason))
			continue
		}
		if levelSet {
			continue
		}
		levelSet = true
		row.Level = r.Verdict
		if r.ModelMayHaveChanged {
			row.Level = ReproInconclusive + " (the model may have changed)"
		}
		notes = append([]string{fmt.Sprintf("n=%d, %+.2f [%+.2f, %+.2f], by %s", r.N, r.Delta, r.Lo, r.Hi, r.Reproducer)}, notes...)
	}
	row.Reproduction = strings.Join(notes, "; ")
	return row
}

func beganBefore(started, cut string) string {
	if started == "" || cut == "" {
		return "unknown"
	}
	if started < cut {
		return "yes"
	}
	return "no"
}

// RenderResultsTable is the markdown table, newest run first; with no
// rows it is one line saying so.
func RenderResultsTable(rows []ResultsRow) string {
	if len(rows) == 0 {
		return "No community submissions yet.\n"
	}
	sorted := append([]ResultsRow(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].StartedOn != sorted[j].StartedOn {
			return sorted[i].StartedOn > sorted[j].StartedOn
		}
		return sorted[i].ID < sorted[j].ID
	})
	var b strings.Builder
	b.WriteString("| Level | Model | Scaffold | Task set | Cut date | Began before cut | Harness build | Submitter | Verified by | Reproduction | Submission |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, r := range sorted {
		cells := []string{r.Level, r.Model, r.Scaffold, r.TaskSet, r.CutDate, r.BeganBefore, r.HarnessBuild, r.Submitter, r.VerifiedBy, r.Reproduction, r.ID}
		for i, c := range cells {
			cells[i] = tableCell(c)
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	return b.String()
}

// tableCell keeps submitted text inert on the published page: no newline,
// HTML escaped (MkDocs passes raw HTML through), and the markdown characters
// that make a link, emphasis or code, or end a cell, escaped.
func tableCell(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ",
		"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;",
		`\`, `\\`, "|", `\|`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`,
		"*", `\*`, "_", `\_`, "`", "\\`", "!", `\!`, "~", `\~`, "$", `\$`).Replace(strings.TrimSpace(s))
	if s == "" {
		return "–"
	}
	return s
}
