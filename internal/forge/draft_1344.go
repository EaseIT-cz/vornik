package forge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// What a mission reads of a draft it opened (GitHub #1344; missions design 10.24).

// DraftReader is implemented by a provider that can say what is still open on
// a change request. It only reads.
type DraftReader interface {
	ReadChangeRequest(ctx context.Context, repo string, number int) (ChangeRequest, error)
	// OpenNotes returns the unresolved review threads, and the newest other
	// comments and review texts, the oldest first. more: there are others.
	OpenNotes(ctx context.Context, repo string, number int) (notes []ReviewNote, more bool, err error)
	// FailedChecks reads the checks of sha, the head commit of the change
	// request. GitLab can run them on a merge commit made of it (GitHub #1137).
	FailedChecks(ctx context.Context, repo string, number int, sha string) (CheckReport, error)
}

// ChangeRequest is a pull or merge request as it is now.
type ChangeRequest struct {
	URL     string
	Open    bool
	Draft   bool
	Branch  string // "" when it is a branch of another repository
	HeadSHA string
}

// NotWorkable says why a mission may not add to the change request it opened
// from branch, "" when it may.
func (c ChangeRequest) NotWorkable(branch string) string {
	switch {
	case !c.Open:
		return "it is closed or merged"
	case !c.Draft:
		return "it is no longer a draft: a person has taken it over"
	case c.Branch == "" || c.Branch != branch:
		return "its branch is not the one the mission made"
	}
	return ""
}

// ReviewNote is one comment. Its text was written by somebody outside.
type ReviewNote struct {
	Path    string // the file, "" for the whole change
	Line    int
	Body    string
	At      time.Time // of its newest part
	Trusted bool      // the writer has write access to the repository
	Thread  bool      // it stays open until a person resolves it
}

// CheckReport is what the checks of one commit say.
type CheckReport struct {
	Examined  int
	More      bool // not all checks were examined
	Cancelled int  // also those that failed only because others were cancelled
	Running   int
	Failed    []FailedCheck
}

// FailedCheck is one check that failed. Its texts come from outside.
type FailedCheck struct {
	Name, Conclusion, Summary string
	Log                       string // the end of its log
	LogProblem                string // why there is no log
}

// RoundMarker is in the comment a mission's round leaves, so that the next
// round does not read it as a request.
const RoundMarker = "<!-- vornik-mission-round -->"

// The limits of what FailedChecks reads of logs.
const (
	MaxFailedLogs = 5
	MaxLogExcerpt = 6000 // characters
	maxLogRead    = 32 << 20
	maxLogKept    = 256 << 10
)

// LogEnd reads a log to its end and returns the last part of it.
func LogEnd(r io.Reader) ([]byte, error) { return lastBytes(r, maxLogRead, maxLogKept) }

// lastBytes reads r to its end, at most limit bytes, and returns the last n.
func lastBytes(r io.Reader, limit, n int) ([]byte, error) {
	var kept []byte
	part := make([]byte, 32<<10)
	for total := 0; ; {
		m, err := r.Read(part)
		if total += m; total > limit {
			return nil, fmt.Errorf("it is longer than %d MB", limit>>20)
		}
		if kept = append(kept, part[:m]...); len(kept) > 2*n {
			kept = append(kept[:0], kept[len(kept)-n:]...)
		}
		if err == io.EOF {
			return kept[max(0, len(kept)-n):], nil
		}
		if err != nil {
			return nil, errors.New("the transfer broke off")
		}
	}
}

// TailRunes is the last n characters of s, marked when something was cut.
func TailRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return "…" + string(r[len(r)-n:])
	}
	return s
}
