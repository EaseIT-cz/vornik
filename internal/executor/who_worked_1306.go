package executor

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// ModelUsageReader is the part of the usage ledger WhoWorked reads.
type ModelUsageReader interface {
	List(ctx context.Context, f persistence.TaskLLMUsageFilter) ([]*persistence.TaskLLMUsage, error)
}

// WhoWorked says which model did a task's steps and which checked them, from the
// recorded calls (GitHub #1306; missions design 10.19): "a worked (brief, fix).
// b checked (review)." A step checks when the workflow says independent_of.
// It is "" when no call of a step is recorded.
func WhoWorked(ctx context.Context, usage ModelUsageReader, taskID string, wf *registry.Workflow) (string, error) {
	source := persistence.TaskLLMUsageSourceWorkflowStep
	rows, err := usage.List(ctx, persistence.TaskLLMUsageFilter{TaskID: &taskID, Source: &source, PageSize: 1000})
	if err != nil {
		return "", err
	}
	slices.SortStableFunc(rows, func(a, b *persistence.TaskLLMUsage) int { return a.RecordedAt.Compare(b.RecordedAt) })
	type part struct {
		model, verb string
		steps       []string
	}
	var parts []*part
	for _, r := range rows {
		if r.Model == "" || r.StepID == "" {
			continue
		}
		verb := "worked"
		if wf != nil && len(wf.Steps[r.StepID].IndependentOf) > 0 {
			verb = "checked"
		}
		at := slices.IndexFunc(parts, func(p *part) bool { return p.model == r.Model && p.verb == verb })
		if at < 0 {
			at, parts = len(parts), append(parts, &part{model: r.Model, verb: verb})
		}
		if !slices.Contains(parts[at].steps, r.StepID) {
			parts[at].steps = append(parts[at].steps, r.StepID)
		}
	}
	slices.SortStableFunc(parts, func(a, b *part) int { return cmp.Compare(b.verb, a.verb) }) // the work first
	var said []string
	for _, p := range parts {
		said = append(said, p.model+" "+p.verb+" ("+strings.Join(p.steps, ", ")+").")
	}
	return strings.Join(said, " "), nil
}
