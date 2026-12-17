package forge

// GitHub #801 C and F (github-app-channel design, "A review good by
// default"): keep only findings grounded in the diff and free of secrets,
// and the check run that carries them.

import (
	"encoding/json"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/secrets"
)

// reviewFinding is one finding of the adjudicator's verdict.
type reviewFinding struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Severity string `json:"severity"` // blocker, major, minor, nit
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

// UnmarshalJSON reads the explanation under detail, else description,
// explanation or body: a model that names the field otherwise left the
// finding a bare title on PR #1056 (GitHub #1078). An alias is taken only
// when it is a JSON string; any other value is ignored, as an unknown key
// was before, so it never fails the verdict's decode for extractReview's
// other callers (gating, canary scoring).
func (f *reviewFinding) UnmarshalJSON(b []byte) error {
	type plain reviewFinding
	var v struct {
		plain
		Description json.RawMessage `json:"description"`
		Explanation json.RawMessage `json:"explanation"`
		Body        json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*f = reviewFinding(v.plain)
	// Precedence: detail, then description, explanation, body; the first
	// non-blank string wins.
	for _, alt := range []json.RawMessage{v.Description, v.Explanation, v.Body} {
		var s string
		if strings.TrimSpace(f.Detail) == "" && json.Unmarshal(alt, &s) == nil {
			f.Detail = s
		}
	}
	return nil
}

// noDetail is Vornik's text for a kept finding the model gave no
// explanation (GitHub #1078): a finding is never posted as a bare title.
const noDetail = "No explanation was produced for this finding."

// groundResult is what grounding kept and why it dropped the rest.
type groundResult struct {
	Kept       []reviewFinding
	Ungrounded int // the cited file:line is not an added line
	Echoed     int // the text holds a secret-shaped value
	NoDetail   int // kept with noDetail in place of an empty explanation
}

// groundFindings drops a finding whose file:line is not an added line of the
// diff, or whose text the detector flags. A nil detector drops every
// finding's text check as failed: nothing unscanned goes out.
func groundFindings(fs []reviewFinding, added addedLines, d secrets.Detector) groundResult {
	var r groundResult
	for _, f := range fs {
		if !added.has(f.File, f.Line) {
			r.Ungrounded++
			continue
		}
		// GitHub #1078: the placeholder goes in before the scan, so the scan
		// covers every byte of the detail that is posted.
		bare := strings.TrimSpace(f.Detail) == ""
		if bare {
			f.Detail = noDetail
		}
		// #838: one scan, over every field the finding publishes (the
		// severity is written into its inline comment).
		if d == nil || len(publicationFindings(d, f.Severity+"\n"+f.Title+"\n"+f.Detail)) > 0 {
			r.Echoed++
			forgeReviewRedactions.WithLabelValues("grounded").Inc() // review 82a3 L5
			continue
		}
		if bare {
			r.NoDetail++
		}
		r.Kept = append(r.Kept, f)
	}
	return r
}

// checkRunAnnotationCap is GitHub's limit per check-run request.
const checkRunAnnotationCap = 50

// checkRunConclusion is neutral by default; from_verdict fails on a kept
// blocker and succeeds otherwise.
func checkRunConclusion(mode string, kept []reviewFinding) string {
	if mode != "from_verdict" {
		return "neutral"
	}
	for _, f := range kept {
		if f.Severity == "blocker" {
			return "failure"
		}
	}
	return "success"
}

// checkRunAnnotations maps kept findings to annotations, up to the cap.
func checkRunAnnotations(kept []reviewFinding) []map[string]any {
	var out []map[string]any
	for _, f := range kept {
		if len(out) == checkRunAnnotationCap {
			break
		}
		level := "notice"
		switch f.Severity {
		case "blocker":
			level = "failure"
		case "major":
			level = "warning"
		}
		out = append(out, map[string]any{"path": f.File, "start_line": f.Line, "end_line": f.Line,
			"annotation_level": level, "title": f.Title, "message": f.Detail})
	}
	return out
}

// checkRunTitle is "N findings (B blockers)".
func checkRunTitle(kept []reviewFinding) string {
	blockers := 0
	for _, f := range kept {
		if f.Severity == "blocker" {
			blockers++
		}
	}
	return fmt.Sprintf("%d findings (%d blockers)", len(kept), blockers)
}

// renderGrounded is the review body: summary, kept findings by severity,
// then what was dropped and what was not read.
func renderGrounded(summary string, g groundResult, notRead []string) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(summary))
	b.WriteString("\n")
	// GitHub #1078: the summary is the model's and is written before
	// grounding, so it may name a dropped finding; the count below is
	// Vornik's, of what is actually posted.
	fmt.Fprintf(&b, "\nVornik posts %d findings, listed below.", len(g.Kept))
	if dropped := g.Ungrounded + g.Echoed; dropped > 0 {
		fmt.Fprintf(&b, " The summary above was written before %d findings were dropped; a finding it describes that is not listed here was not posted.", dropped)
	}
	b.WriteString("\n")
	for _, sev := range []string{"blocker", "major", "minor", "nit"} {
		var lines []string
		for _, f := range g.Kept {
			if f.Severity == sev {
				lines = append(lines, fmt.Sprintf("- `%s:%d` **%s** %s", f.File, f.Line, f.Title, f.Detail))
			}
		}
		if len(lines) > 0 {
			b.WriteString("\n**" + strings.ToUpper(sev[:1]) + sev[1:] + "**\n" + strings.Join(lines, "\n") + "\n")
		}
	}
	if g.NoDetail > 0 {
		fmt.Fprintf(&b, "\n%d findings came without an explanation; Vornik posted them as named.\n", g.NoDetail)
	}
	if g.Ungrounded > 0 {
		fmt.Fprintf(&b, "\nVornik dropped %d findings that cited lines outside the diff.\n", g.Ungrounded)
	}
	if g.Echoed > 0 {
		fmt.Fprintf(&b, "\nVornik dropped %d findings whose text held a secret-shaped value.\n", g.Echoed)
	}
	if len(notRead) > 0 {
		fmt.Fprintf(&b, "\nNot reviewed: %d files (%s).\n", len(notRead), strings.Join(notRead, ", "))
	}
	return b.String()
}
