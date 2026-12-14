package executor

import (
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// parallelBaseFor records what a decide join needs from a fan-out
// (collaborative-steps design §2.2a, #606): the main project directory's HEAD
// at fan-out, each branch's id and model, and the branches' role.
func parallelBaseFor(step registry.WorkflowStep, stepID string, attempt int, head string) *ParallelBaseState {
	b := &ParallelBaseState{StepID: stepID, Attempt: attempt, BaseCommit: head}
	for _, br := range step.Branches {
		b.BranchIDs = append(b.BranchIDs, br.ID)
		b.Models = append(b.Models, br.Model)
		if b.Role == "" {
			b.Role = br.Role
		}
	}
	return b
}

// noMergeBack reports whether the task is an `attempts` child whose work
// must not merge back (#606).
func noMergeBack(task *persistence.Task) bool {
	if task == nil {
		return false
	}
	nmb, _ := attemptChild(task.Payload)
	return nmb
}

// attemptBase is the commit an `attempts` child's worktree starts from, or ""
// for every other task (HEAD).
func attemptBase(task *persistence.Task) string {
	if task == nil {
		return ""
	}
	nmb, base := attemptChild(task.Payload)
	if !nmb {
		return ""
	}
	return base
}

// RecordAttemptWorktreeDiscarded counts one discarded attempt worktree.
func (m *Metrics) RecordAttemptWorktreeDiscarded(projectID string) {
	if m == nil || m.AttemptWorktreesDiscardedTotal == nil {
		return
	}
	m.AttemptWorktreesDiscardedTotal.WithLabelValues(projectID).Inc()
}

// RecordDecide counts a decide step's result and its candidates' statuses.
func (m *Metrics) RecordDecide(projectID, result string, statuses []string) {
	if m == nil || m.DecideOutcomesTotal == nil || m.DecideCandidatesTotal == nil {
		return
	}
	m.DecideOutcomesTotal.WithLabelValues(projectID, result).Inc()
	for _, s := range statuses {
		m.DecideCandidatesTotal.WithLabelValues(projectID, s).Inc()
	}
}

// baseFromChildren returns the base commit the fan-out stamped on its
// attempts children, or "" when they carry none.
func baseFromChildren(children []*persistence.Task) string {
	for _, c := range children {
		if _, base := attemptChild(c.Payload); base != "" {
			return base
		}
	}
	return ""
}
