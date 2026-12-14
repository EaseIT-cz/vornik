// Package verification reports which stored verdicts about a task's result
// tell good results from bad ones, per project, workflow and source
// (2026-12-11-verified-outcome-learning-design.md, amendment "slice 1 is a
// report over the tables that exist", GitHub #1062).
//
// It measures and changes nothing: no learning or healing path reads it yet.
package verification

import (
	"fmt"
	"sort"

	"vornik.io/vornik/internal/persistence"
)

// Source states.
const (
	StateInsufficient = "insufficient"
	StateSaturated    = "saturated"
	StateInformative  = "informative"
	StateDisagrees    = "disagrees"
)

// WorkflowNone groups a project's tasks that have no workflow.
const WorkflowNone = "(none)"

// The rules of the proposal's §3, as slice 1 reads them.
const (
	// MaxDecided is how many of a source's newest decided verdicts count.
	MaxDecided = 50
	// MinDecided is the fewest decided verdicts a state is given on.
	MinDecided = 30
	// SaturationShare: a source whose pass or fail share is under this is
	// saturated.
	SaturationShare = 0.10
	// MinShared is the fewest tasks two sources must share to be compared.
	MinShared = 20
	// AgreeAbove: a source must agree with a more independent one on more
	// than this share of their shared tasks, or it disagrees.
	AgreeAbove = 0.70
)

// independence ranks sources; a source is compared with every higher one.
var independence = map[string]int{
	persistence.TaskVerdictSourceTester: 1,
	persistence.TaskVerdictSourceJudge:  2,
	persistence.TaskVerdictSourceRating: 3,
}

// Row is one (project, workflow, source) and its state.
type Row struct {
	ProjectID  string
	WorkflowID string
	Source     string
	State      string
	// Pass and Fail count the decided verdicts in the window (at most
	// MaxDecided); Abstain and Skipped count every abstention and every
	// unmapped value in the period the caller read.
	Pass, Fail, Abstain, Skipped int
	// Against, Agree and Shared describe the comparison that decided the
	// state: the disagreeing source when there is one, else the most
	// independent source compared. Against is "" when nothing was compared.
	Against       string
	Agree, Shared int
}

// Item is the row's fixed-shape detail line for the doctor check.
func (r Row) Item() string {
	s := fmt.Sprintf("%s/%s %s %s pass=%d fail=%d abstain=%d", r.ProjectID, r.WorkflowID, r.Source, r.State, r.Pass, r.Fail, r.Abstain)
	if r.Skipped > 0 {
		s += fmt.Sprintf(" skipped=%d", r.Skipped)
	}
	if r.Against != "" {
		s += fmt.Sprintf(" agree=%d/%d vs %s", r.Agree, r.Shared, r.Against)
	}
	return s
}

type groupKey struct{ project, workflow, source string }

type group struct {
	decided []persistence.TaskVerdict
	abstain int
	skipped int
}

// Classify groups the verdicts by (project, workflow, source) and states
// each group. Rows come back sorted by project, workflow, then source.
func Classify(in []persistence.TaskVerdict) []Row {
	groups := map[groupKey]*group{}
	for _, v := range in {
		wf := v.WorkflowID
		if wf == "" {
			wf = WorkflowNone
		}
		k := groupKey{v.ProjectID, wf, v.Source}
		g := groups[k]
		if g == nil {
			g = &group{}
			groups[k] = g
		}
		switch v.Verdict {
		case persistence.TaskVerdictPass, persistence.TaskVerdictFail:
			g.decided = append(g.decided, v)
		case persistence.TaskVerdictAbstain:
			g.abstain++
		default:
			g.skipped++
		}
	}
	windows := map[groupKey]map[string]string{} // task -> verdict, newest MaxDecided
	for k, g := range groups {
		sort.Slice(g.decided, func(i, j int) bool {
			if !g.decided[i].RecordedAt.Equal(g.decided[j].RecordedAt) {
				return g.decided[i].RecordedAt.After(g.decided[j].RecordedAt)
			}
			return g.decided[i].TaskID > g.decided[j].TaskID
		})
		if len(g.decided) > MaxDecided {
			g.decided = g.decided[:MaxDecided]
		}
		w := make(map[string]string, len(g.decided))
		for _, v := range g.decided {
			w[v.TaskID] = v.Verdict
		}
		windows[k] = w
	}
	rows := make([]Row, 0, len(groups))
	for k, g := range groups {
		rows = append(rows, classifyGroup(k, g, windows))
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.ProjectID != b.ProjectID {
			return a.ProjectID < b.ProjectID
		}
		if a.WorkflowID != b.WorkflowID {
			return a.WorkflowID < b.WorkflowID
		}
		return a.Source < b.Source
	})
	return rows
}

func classifyGroup(k groupKey, g *group, windows map[groupKey]map[string]string) Row {
	r := Row{ProjectID: k.project, WorkflowID: k.workflow, Source: k.source, Abstain: g.abstain, Skipped: g.skipped}
	for _, v := range g.decided {
		if v.Verdict == persistence.TaskVerdictPass {
			r.Pass++
		} else {
			r.Fail++
		}
	}
	decided := r.Pass + r.Fail
	switch {
	case decided < MinDecided:
		r.State = StateInsufficient
	case float64(min(r.Pass, r.Fail))/float64(decided) < SaturationShare:
		r.State = StateSaturated
	default:
		r.State = StateInformative
	}
	compareWithMoreIndependent(&r, k, windows)
	return r
}

// compareWithMoreIndependent compares the row's window with every more
// independent source's window in the same project and workflow, most
// independent first. A disagreement overrides informative.
func compareWithMoreIndependent(r *Row, k groupKey, windows map[groupKey]map[string]string) {
	rank := independence[k.source]
	var others []string
	for src, rk := range independence {
		if rk > rank {
			others = append(others, src)
		}
	}
	sort.Slice(others, func(i, j int) bool { return independence[others[i]] > independence[others[j]] })
	mine := windows[k]
	for _, src := range others {
		theirs, ok := windows[groupKey{k.project, k.workflow, src}]
		if !ok {
			continue
		}
		shared, agree := 0, 0
		for task, v := range mine {
			if w, ok := theirs[task]; ok {
				shared++
				if w == v {
					agree++
				}
			}
		}
		if shared < MinShared {
			continue
		}
		disagrees := float64(agree)/float64(shared) <= AgreeAbove
		if r.Against == "" || disagrees {
			r.Against, r.Agree, r.Shared = src, agree, shared
		}
		if disagrees {
			if r.State == StateInformative {
				r.State = StateDisagrees
			}
			return
		}
	}
}
