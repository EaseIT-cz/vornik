package forge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// IssueCommenter posts a comment on an issue. Separate from IssueGroomer, so
// that a forge without the grooming calls has it too (GitHub #1137).
type IssueCommenter interface {
	// AddComment posts body as Vornik's own user.
	AddComment(ctx context.Context, repo string, number int, body string) error
}

// IssueGroomer optionally exposes the weekly grooming job's provider calls
// (GitHub #965; github-app-channel design, "Phase 2b"). Separate from
// IssueWriter so a provider without them keeps compiling.
type IssueGroomer interface {
	IssueCommenter
	// MoveLabel adds to and removes from, under the provider's issue lock. A
	// from already gone counts as removed. No other label comes off.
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
	// identical, behind (sha is an ancestor), ahead or diverged. GitLab's
	// provider says only behind or diverged.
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

// EvidenceComment checks an evidence close and returns its comment, led by a
// marker that shows a retry that it was posted.
func EvidenceComment(repo string, number int, s EvidenceClose) (marker, body string, err error) {
	if s.Reason != CloseCompleted && s.Reason != CloseNotPlanned {
		return "", "", fmt.Errorf("forge: invalid close reason %q", s.Reason)
	}
	if strings.TrimSpace(s.Comment) == "" || len(s.Comment) > MaxIssueTextBytes || !utf8.ValidString(s.Comment) || strings.TrimSpace(s.Key) == "" {
		return "", "", fmt.Errorf("forge: invalid evidence close")
	}
	marker = fmt.Sprintf("<!-- vornik-grooming-close:%x -->", sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s", strings.ToLower(repo), number, s.Key))))
	return marker, marker + "\n" + s.Comment, nil
}

// ErrLabelScope refuses a label that the forge would put in the place of
// another one (GitLab's scoped labels, key::value; GitHub #1137). It names no
// label: one on the issue is somebody else's text.
var ErrLabelScope = errors.New("nothing was written: two labels would have the same scope (the part before ::), and GitLab would remove one of them. Only forge_move_label replaces a label, the one it names in from")
