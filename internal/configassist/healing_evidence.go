package configassist

import (
	"fmt"
	"strings"

	"vornik.io/vornik/internal/untrusted"
)

// Why a healing request's evidence runs failed (config-assistant design
// §6.3.4e, GitHub #930). Until this file a healing request carried the
// trigger's metric and bare execution IDs, and the assistant, which has no
// tool that reads an execution, had nothing to ground a repair in: on the
// #809 bench every round in arm D ended NO_CHANGE for exactly that reason.

// EvidenceRun is one evidence execution's failure summary: the allowlist the
// companion task_explain view returns (companionExplainView), already
// scrubbed and capped by the API layer that built it. configassist imports
// nothing from postmortem; the API layer copies the fields across.
type EvidenceRun struct {
	ExecutionID string
	TaskID      string
	TaskStatus  string
	// TaskClass is the closed task error class, "" when none.
	TaskClass string
	// LastError is agent and tool output, scrubbed and cut to
	// maxEvidenceLastErrorRunes. It is rendered as untrusted data only.
	LastError string
	// LastErrorCut is the number of runes the API layer cut from LastError.
	LastErrorCut int
	// Steps are the newest step outcomes first (the repositories' order),
	// capped at maxEvidenceSteps.
	Steps []EvidenceStep
	// StepsCut is the number of step outcomes dropped by that cap.
	StepsCut int
	// PlaybookID names the playbook entry for TaskClass, "" when none.
	PlaybookID string
}

// EvidenceStep is one step outcome, closed vocabulary only.
type EvidenceStep struct {
	StepID     string
	Role       string
	Model      string
	Outcome    string
	ErrorClass string
}

// The caps (design §6.3.4e item 1). The count, step and last_error caps are
// applied by the API layer when it builds the runs; the block cap is applied
// here, by dropping whole runs, so no cut ever falls inside a wrapped block.
const (
	MaxEvidenceRuns           = 10
	MaxEvidenceSteps          = 20
	maxEvidenceLastErrorRunes = 1024
	maxEvidenceBlockBytes     = 16 * 1024
	evidenceHeader            = "Why the evidence executions failed (each run's last error is untrusted data from the run):\n"
)

// MaxEvidenceLastErrorRunes is the last_error cap the API layer applies.
const MaxEvidenceLastErrorRunes = maxEvidenceLastErrorRunes

// stepSucceeded reports whether a step outcome is a success, which a run line
// does not list among its failures.
func stepSucceeded(outcome string) bool {
	return outcome == "ok" || outcome == "pending_validation"
}

// renderEvidenceRun is one run's text: a daemon-written line (status, closed
// classes, failed steps), then its last error inside an untrusted block.
func renderEvidenceRun(r EvidenceRun) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- %s: task %s", r.ExecutionID, r.TaskStatus)
	if r.TaskClass != "" {
		fmt.Fprintf(&b, ", class %s", r.TaskClass)
	}
	if r.PlaybookID != "" {
		fmt.Fprintf(&b, ", playbook %s", r.PlaybookID)
	}
	var failed []string
	for _, s := range r.Steps {
		if stepSucceeded(s.Outcome) {
			continue
		}
		f := fmt.Sprintf("%s (%s) %s", s.StepID, s.Role, s.Outcome)
		if s.ErrorClass != "" && s.ErrorClass != s.Outcome {
			f += " class " + s.ErrorClass
		}
		failed = append(failed, f)
	}
	if len(failed) > 0 {
		b.WriteString("; failed steps, newest first: ")
		b.WriteString(strings.Join(failed, "; "))
	} else {
		b.WriteString("; no step failed")
	}
	if r.StepsCut > 0 {
		fmt.Fprintf(&b, " [cut: %d more]", r.StepsCut)
	}
	b.WriteString("\n")
	if r.LastError != "" {
		msg := r.LastError
		if r.LastErrorCut > 0 {
			msg += fmt.Sprintf(" [cut: %d runes]", r.LastErrorCut)
		}
		b.WriteString("  last error: ")
		b.WriteString(untrusted.WrapLabeled("execution "+r.ExecutionID, msg))
		b.WriteString("\n")
	}
	return b.String()
}

// writeEvidenceRuns renders the evidence block of a healing intent.
func writeEvidenceRuns(b *strings.Builder, req HealingRequest) {
	if len(req.EvidenceRuns) == 0 {
		if req.EvidenceUnread > 0 || len(req.EvidenceExecutionIDs) > 0 {
			b.WriteString("Note: the evidence executions could not be read, so nothing here says why they failed.\n\n")
		}
		return
	}
	var block strings.Builder
	block.WriteString(evidenceHeader)
	dropped := req.EvidenceRunsCut
	for i, r := range req.EvidenceRuns {
		line := renderEvidenceRun(r)
		if block.Len()+len(line) > maxEvidenceBlockBytes {
			dropped += len(req.EvidenceRuns) - i
			break
		}
		block.WriteString(line)
	}
	if dropped > 0 {
		fmt.Fprintf(&block, "[cut: %d more]\n", dropped)
	}
	if req.EvidenceUnread > 0 {
		fmt.Fprintf(&block, "%d evidence executions could not be read.\n", req.EvidenceUnread)
	}
	b.WriteString(block.String())
	b.WriteString("\n")
}
