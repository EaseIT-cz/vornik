package agentbench

// GitHub #1062 D (agent-quality benchmark design, amendment 2026-12-09
// #1062 D): a learning study records what learning did on each run, the
// pre-registration declares the share of runs where it must act, and a
// pilot check stops an arm whose learning does not act. §12.51 counted this
// by hand after five days; this makes it mechanical and early.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
)

// LearningGate is the pre-registration's learning floor.
type LearningGate struct {
	// Arms are the learning arms the gate applies to; each is a
	// pre-registered arm.
	Arms []string `json:"arms"`
	// PilotRuns is how many examined measured runs the pilot judges.
	PilotRuns int `json:"pilotRuns"`
	// MinActedShare is the share of runs in which learning must act.
	MinActedShare float64 `json:"minActedShare"`
	// AssumedEffect is the largest change learning can make to one touched
	// run, in the pre-registered metric's units. The floor must be at least
	// TargetDelta / AssumedEffect.
	AssumedEffect float64 `json:"assumedEffect"`
	// PilotEvidence names the pilot journals the floor was measured on.
	PilotEvidence string `json:"pilotEvidence"`
}

// learningActSurfaces are the instinct_applications surfaces whose rows mean
// learned content changed what a run did (the design's allowlist table).
// failed_task_ui is shown only to the operator; a surface not listed is not
// counted and is reported, so a new surface is a visible decision.
var learningActSurfaces = map[string]bool{
	"lead_recovery":      true,
	"step_retry":         true,
	"tool_budget":        true,
	"architect_evidence": true,
}

// floorTolerance absorbs float rounding when the floor equals TargetDelta /
// AssumedEffect.
const floorTolerance = 1e-9

func (p PreRegistration) validateLearningGate() error {
	g := p.LearningGate
	if g == nil {
		return nil
	}
	if p.EffectiveKind() != RunKindComparison {
		return fmt.Errorf("learningGate: a %s pre-registration measures one arm and has no learning to gate", p.EffectiveKind())
	}
	if len(g.Arms) == 0 {
		return fmt.Errorf("learningGate names no arm")
	}
	declared := map[string]bool{}
	for _, a := range p.Arms {
		declared[a] = true
	}
	for _, a := range g.Arms {
		if !declared[a] {
			return fmt.Errorf("learningGate names arm %q, which the pre-registration does not declare (declared: %s)", a, strings.Join(p.Arms, ", "))
		}
	}
	if g.PilotRuns <= 0 {
		return fmt.Errorf("learningGate.pilotRuns must be positive, got %d", g.PilotRuns)
	}
	if p.ComputedPairs > 0 && g.PilotRuns > p.ComputedPairs {
		return fmt.Errorf("learningGate.pilotRuns %d exceeds the study's %d pairs: the pilot could never finish", g.PilotRuns, p.ComputedPairs)
	}
	if !(g.MinActedShare > 0 && g.MinActedShare <= 1) {
		return fmt.Errorf("learningGate.minActedShare must be in (0, 1], got %v", g.MinActedShare)
	}
	if !(g.AssumedEffect > 0) || math.IsInf(g.AssumedEffect, 0) {
		return fmt.Errorf("learningGate.assumedEffect must be positive, got %v", g.AssumedEffect)
	}
	if strings.HasSuffix(strings.TrimSpace(p.Metric), "_rate") && g.AssumedEffect > 1 {
		return fmt.Errorf("learningGate.assumedEffect %v on rate metric %q: no rate moves by more than 1", g.AssumedEffect, p.Metric)
	}
	need := p.TargetDelta / g.AssumedEffect
	if g.MinActedShare < need-floorTolerance {
		return fmt.Errorf("learningGate.minActedShare %.3f is below targetDelta / assumedEffect = %.3f: if fewer runs act, "+
			"the arm cannot show the pre-registered effect (a floor above 1 means no share can)", g.MinActedShare, need)
	}
	if strings.TrimSpace(g.PilotEvidence) == "" {
		return fmt.Errorf("learningGate.pilotEvidence is empty: name the pilot journals the floor was measured on")
	}
	return nil
}

// LearningActs counts what learning did in a run's executions: instinct
// applications on the allowlisted surfaces (withheld results excluded),
// executions that used a workflow with a promoted healing candidate, and
// healing trials whose evidence names the execution. unknown lists the
// surfaces seen that the allowlist does not name. An error means not
// examined, never zero.
func (s *SQLTraceStore) LearningActs(ctx context.Context, executionIDs []string) (acts map[string]int, unknown []string, err error) {
	if s == nil || s.DB == nil {
		return nil, nil, fmt.Errorf("trace store has no database")
	}
	acts = map[string]int{}
	seenUnknown := map[string]bool{}
	a1 := s.Dialect.arg(1)
	for _, execID := range executionIDs {
		rows, err := s.DB.QueryContext(ctx, `SELECT surface, COUNT(*) FROM instinct_applications
			WHERE execution_id = `+a1+` AND result NOT LIKE 'withheld%' GROUP BY surface`, execID)
		if err != nil {
			return nil, nil, fmt.Errorf("read instinct applications for %s: %w", execID, err)
		}
		for rows.Next() {
			var surface string
			var n int
			if err := rows.Scan(&surface, &n); err != nil {
				_ = rows.Close()
				return nil, nil, fmt.Errorf("scan instinct application: %w", err)
			}
			switch {
			case learningActSurfaces[surface]:
				acts["instinct:"+surface] += n
			case surface != "failed_task_ui":
				seenUnknown[surface] = true
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, nil, err
		}
		_ = rows.Close()

		var promoted int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM executions e
			JOIN workflow_healing_candidates c ON c.project_id = e.project_id AND c.workflow_id = e.workflow_id
			WHERE e.id = `+a1+` AND c.status = 'promoted' AND c.promoted_at IS NOT NULL
			AND c.promoted_at <= COALESCE(e.started_at, e.created_at)`, execID).Scan(&promoted); err != nil {
			return nil, nil, fmt.Errorf("read promoted healing for %s: %w", execID, err)
		}
		if promoted > 0 {
			acts["healing:promoted_workflow"]++
		}
		var trials int
		if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflow_healing_trials
			WHERE CAST(evidence_execution_ids AS TEXT) LIKE `+s.likeQuoted(1), execID).Scan(&trials); err != nil {
			return nil, nil, fmt.Errorf("read healing trials for %s: %w", execID, err)
		}
		if trials > 0 {
			acts["healing:trial"] += trials
		}
	}
	for k := range seenUnknown {
		unknown = append(unknown, k)
	}
	sort.Strings(unknown)
	return acts, unknown, nil
}

// likeQuoted is a LIKE pattern matching a JSON array that holds the
// argument as a quoted string.
func (s *SQLTraceStore) likeQuoted(n int) string {
	return `'%"' || ` + s.Dialect.arg(n) + ` || '"%'`
}

// RunActed reports whether learning acted on a run: any count above zero.
func RunActed(acts map[string]int) bool {
	for _, n := range acts {
		if n > 0 {
			return true
		}
	}
	return false
}

// PilotRun is one measured run as the pilot sees it.
type PilotRun struct {
	Examined bool
	Acts     map[string]int
}

// Pilot check exit codes: the study driver branches on these, never on the
// printed text.
const (
	PilotNotYet      = 0
	PilotUsage       = 1
	PilotReadError   = 2
	PilotBelowFloor  = 3
	PilotNotExamined = 4
	PilotPassed      = 5
)

// PilotResult is the pilot's verdict and what it printed.
type PilotResult struct {
	Code    int
	Summary string
}

// PilotVerdict judges the first g.PilotRuns examined runs. An unexamined run
// is skipped, never read as zero; more skips than PilotRuns before the
// pilot fills is a systematic failure (PilotNotExamined). Later runs never
// change the verdict.
func PilotVerdict(g LearningGate, runs []PilotRun) PilotResult {
	var pilot []PilotRun
	skipped := 0
	for _, r := range runs {
		if len(pilot) == g.PilotRuns {
			break
		}
		if !r.Examined {
			skipped++
			if skipped > g.PilotRuns {
				return PilotResult{PilotNotExamined, fmt.Sprintf("learning acts not examined for %d runs before the pilot filled (%d of %d examined): a systematic read failure", skipped, len(pilot), g.PilotRuns)}
			}
			continue
		}
		pilot = append(pilot, r)
	}
	if len(pilot) < g.PilotRuns {
		return PilotResult{PilotNotYet, fmt.Sprintf("pilot: %d of %d examined runs (%d skipped as not examined); %d to go", len(pilot), g.PilotRuns, skipped, g.PilotRuns-len(pilot))}
	}
	acted := 0
	totals := map[string]int{}
	for _, r := range pilot {
		if RunActed(r.Acts) {
			acted++
		}
		for k, n := range r.Acts {
			totals[k] += n
		}
	}
	share := float64(acted) / float64(len(pilot))
	kinds := formatKinds(totals)
	if share < g.MinActedShare-floorTolerance {
		return PilotResult{PilotBelowFloor, fmt.Sprintf("pilot failed: learning acted in %d of %d runs, share %.2f, pre-registered floor %.2f; acts: %s", acted, len(pilot), share, g.MinActedShare, kinds)}
	}
	return PilotResult{PilotPassed, fmt.Sprintf("pilot passed: learning acted in %d of %d runs, share %.2f, floor %.2f; acts: %s", acted, len(pilot), share, g.MinActedShare, kinds)}
}

// formatKinds lists every kind's total, zero kinds included, so a failing
// pilot shows the counts §12.51 made by hand.
func formatKinds(totals map[string]int) string {
	kinds := []string{"instinct:lead_recovery", "instinct:step_retry", "instinct:tool_budget", "instinct:architect_evidence",
		"healing:promoted_workflow", "healing:trial"}
	parts := make([]string, 0, len(kinds))
	for _, k := range kinds {
		parts = append(parts, fmt.Sprintf("%s=%d", k, totals[k]))
	}
	return strings.Join(parts, " ")
}
