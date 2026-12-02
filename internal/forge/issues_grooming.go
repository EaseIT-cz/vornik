package forge

import (
	"context"
	"regexp"
	"strconv"
)

// IssueGroomer optionally exposes the weekly grooming job's provider calls
// (GitHub #965; github-app-channel design, "Phase 2b"). Separate from
// IssueWriter so a provider without them keeps compiling.
type IssueGroomer interface {
	// AddComment posts body on an issue as the App.
	AddComment(ctx context.Context, repo string, number int, body string) error
	// MoveLabel adds to, then removes from, under the provider's issue lock.
	// A from already gone counts as removed.
	MoveLabel(ctx context.Context, repo string, number int, from, to string) error
	// CompareCommit reads the repository's default branch, compares sha
	// against it, and reads sha's message: the evidence an evidence label
	// needs.
	CompareCommit(ctx context.Context, repo, sha string) (CommitEvidence, error)
	// CloseIssueWithEvidence posts the evidence comment once and closes with
	// the reason's state_reason.
	CloseIssueWithEvidence(ctx context.Context, repo string, number int, s EvidenceClose) error
}

// CommitEvidence is what CompareCommit read.
type CommitEvidence struct {
	DefaultBranch string
	// Status is GitHub's compare status of sha against the default branch:
	// identical, behind (sha is an ancestor), ahead or diverged.
	Status  string
	Message string
}

// OnDefaultBranch reports whether the commit is on the default branch.
func (e CommitEvidence) OnDefaultBranch() bool {
	return e.Status == "identical" || e.Status == "behind"
}

// Cites reports whether the commit message names issue n as #n, a whole
// number (so #1 does not match #12).
func (e CommitEvidence) Cites(n int) bool {
	return regexp.MustCompile(`(^|[^0-9A-Za-z_])#` + strconv.Itoa(n) + `([^0-9]|$)`).MatchString(e.Message)
}

// The two close reasons a grooming close takes. A duplicate uses CloseIssue.
const (
	CloseCompleted  = "completed"   // shipped
	CloseNotPlanned = "not_planned" // obsolete
)

// EvidenceClose is one approved grooming close.
type EvidenceClose struct {
	Reason  string // CloseCompleted or CloseNotPlanned
	Comment string // the evidence text, already checked by the daemon
	// Key makes the comment's idempotency marker distinct per proposal (the
	// approval row), so a retried call posts the comment once.
	Key string
}
