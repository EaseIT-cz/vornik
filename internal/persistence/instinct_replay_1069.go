package persistence

import (
	"context"
	"time"
)

// Replay-verified lessons (design 2026-12-10-replay-verified-lessons, #1069).

// ExecutionBaseCommitSetter records the commit an execution's worktree
// started at (§2.1). Both drivers' execution repositories implement it; the
// executor finds it by type assertion, so a repository without it records
// nothing rather than failing.
type ExecutionBaseCommitSetter interface {
	SetBaseCommit(ctx context.Context, executionID, commit string) error
}

// Instinct replay decisions.
const (
	InstinctReplayAdmitted = "admitted"
	InstinctReplayRejected = "rejected"
	// InstinctReplayPending is a claimed judgment whose replays have not all
	// ended (review eba3): the claim comes before the first replay starts,
	// so a crash or a second daemon never starts a lesson's replays twice.
	InstinctReplayPending = "pending"
)

// InstinctReplayRun is one of a judgment's four replays.
type InstinctReplayRun struct {
	Arm    string `json:"arm"` // "lesson" or "placebo"
	TaskID string `json:"task_id"`
	Passed bool   `json:"passed"`
	// Reason says why a replay did not pass: not_completed,
	// step_never_ran, step_not_ok, no_visible_verdict, visible_failed.
	Reason string `json:"reason,omitempty"`
}

// InstinctReplay is one lesson's judgment: its source, its four replays and
// the decision (§2.2 step 6).
type InstinctReplay struct {
	InstinctID        string
	ProjectID         string
	SourceTaskID      string
	SourceExecutionID string
	SourceStepID      string
	BaseCommit        string
	Runs              []InstinctReplayRun
	Decision          string
	DecidedAt         time.Time
}

// InstinctReplayRepository stores lesson judgments. One judgment per
// lesson: Claim refuses a second one for the same instinct.
type InstinctReplayRepository interface {
	// Claim inserts a pending judgment (Decision ignored); ok is false when
	// the lesson already has one, claimed by this daemon or another.
	Claim(ctx context.Context, r *InstinctReplay) (ok bool, err error)
	// SaveRuns records the replays started so far on a pending judgment.
	SaveRuns(ctx context.Context, instinctID string, runs []InstinctReplayRun) error
	// Finish records a pending judgment's runs and decision.
	Finish(ctx context.Context, r *InstinctReplay) error
	// Pending lists a project's pending judgments claimed before staleBefore
	// (abandoned: their claimant crashed or stopped), oldest first.
	Pending(ctx context.Context, projectID string, staleBefore time.Time) ([]*InstinctReplay, error)
	// Reclaim takes over an abandoned pending judgment: it renews the claim
	// only when it is still older than staleBefore, so of two daemons only
	// one wins (review 199b).
	Reclaim(ctx context.Context, instinctID string, staleBefore time.Time) (ok bool, err error)
	// Judged reports whether a lesson has a judgment, pending or decided.
	Judged(ctx context.Context, instinctID string) (bool, error)
	// Admitted returns the ids of a project's admitted lessons.
	Admitted(ctx context.Context, projectID string) (map[string]bool, error)
	// BaseCommit returns the commit an execution's worktree started at, ""
	// when none was recorded.
	BaseCommit(ctx context.Context, executionID string) (string, error)
}
