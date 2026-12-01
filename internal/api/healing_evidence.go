package api

import (
	"context"
	"sort"
	"unicode/utf8"

	"vornik.io/vornik/internal/configassist"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/playbook"
)

// healingEvidenceSet is what healingEvidence hands the producer: the rendered
// runs, how many evidence IDs could not be read, and how many the count cap
// dropped (config-assistant design §6.3.4e).
type healingEvidenceSet struct {
	Runs    []configassist.EvidenceRun
	Unread  int
	RunsCut int
}

// healingEvidence renders why a trigger's evidence executions failed
// (config-assistant design §6.3.4e item 1, GitHub #930).
//
// It keeps an execution only when its project AND workflow are the trigger's,
// renders its task through a copy of the explain renderer with no log fetcher
// and the line scrubber set (scrub before the renderer's cuts, #466 D7), and
// keeps only companionExplainView's allowlist, by calling it. A missing,
// out-of-scope or unrenderable ID counts as unread; the count cap's surplus
// counts as cut. A failure never blocks the repair: the producer goes ahead
// with what rendered.
func (s *Server) healingEvidence(ctx context.Context, t *persistence.HealingTrigger) healingEvidenceSet {
	var out healingEvidenceSet
	if t == nil || len(t.EvidenceExecutionIDs) == 0 {
		return out
	}
	scrub := s.liveLogs().scrub
	if s.explainRenderer == nil || s.executionRepo == nil || scrub == nil {
		s.logger.Warn().Str("trigger_id", t.ID).
			Msg("healing evidence: no explain renderer, execution repository or scrubber; the assistant gets the IDs only")
		out.Unread = len(t.EvidenceExecutionIDs)
		return out
	}

	var inScope []*persistence.Execution
	for _, id := range t.EvidenceExecutionIDs {
		ex, err := s.executionRepo.Get(ctx, id)
		if err != nil || ex == nil || ex.ProjectID != t.ProjectID || ex.WorkflowID != t.WorkflowID {
			out.Unread++
			continue
		}
		inScope = append(inScope, ex)
	}
	sort.SliceStable(inScope, func(i, j int) bool {
		if !inScope[i].CreatedAt.Equal(inScope[j].CreatedAt) {
			return inScope[i].CreatedAt.After(inScope[j].CreatedAt)
		}
		return inScope[i].ID > inScope[j].ID
	})
	if len(inScope) > configassist.MaxEvidenceRuns {
		out.RunsCut = len(inScope) - configassist.MaxEvidenceRuns
		inScope = inScope[:configassist.MaxEvidenceRuns]
	}

	renderer := *s.explainRenderer
	renderer.Logs = nil
	renderer.Scrub = scrub
	for _, ex := range inScope {
		res, err := renderer.Render(ctx, ex.TaskID)
		if err != nil || res == nil {
			s.logger.Warn().Err(err).Str("trigger_id", t.ID).Str("execution_id", ex.ID).
				Msg("healing evidence: the run did not render; it counts as unread")
			out.Unread++
			continue
		}
		view, _ := companionExplainView(ex.TaskID, res.Inputs, scrub)
		out.Runs = append(out.Runs, evidenceRunFromView(ex.ID, view))
	}
	return out
}

// evidenceRunFromView copies companionExplainView's allowlisted fields into
// the plain struct configassist takes, applying the per-run caps.
func evidenceRunFromView(executionID string, view map[string]any) configassist.EvidenceRun {
	r := configassist.EvidenceRun{ExecutionID: executionID}
	r.TaskID, _ = view["task_id"].(string)
	r.TaskStatus, _ = view["task_status"].(string)
	r.TaskClass, _ = view["last_error_class"].(string)
	if pb, ok := view["playbook"].(*playbook.Entry); ok && pb != nil {
		r.PlaybookID = pb.Class
	}
	lastError, _ := view["last_error"].(string)
	r.LastError, r.LastErrorCut = cutRunes(lastError, configassist.MaxEvidenceLastErrorRunes)
	steps, _ := view["step_outcomes"].([]map[string]any)
	if len(steps) > configassist.MaxEvidenceSteps {
		r.StepsCut = len(steps) - configassist.MaxEvidenceSteps
		steps = steps[:configassist.MaxEvidenceSteps]
	}
	for _, st := range steps {
		e := configassist.EvidenceStep{}
		e.StepID, _ = st["step_id"].(string)
		e.Role, _ = st["role"].(string)
		e.Model, _ = st["model"].(string)
		e.Outcome, _ = st["outcome"].(string)
		e.ErrorClass, _ = st["error_class"].(string)
		r.Steps = append(r.Steps, e)
	}
	return r
}

// cutRunes keeps at most n runes of s and reports how many it cut. Not the
// renderer's truncateRunes: that trims, appends an ellipsis and reports no
// count, and the evidence's cut marker needs the count (review a0da F6).
func cutRunes(s string, n int) (string, int) {
	total := utf8.RuneCountInString(s)
	if total <= n {
		return s, 0
	}
	rs := []rune(s)
	return string(rs[:n]), total - n
}

// scrubText is the line scrubber as a plain string function: a text holding
// a secret-shaped line is withheld whole, as companionExplainView does.
func (s *Server) scrubText(text string) string {
	scrub := s.liveLogs().scrub
	if scrub == nil {
		return "[withheld: no scrubber]"
	}
	out, withheld := scrub(text)
	if withheld {
		return "[withheld: secret]"
	}
	return out
}
