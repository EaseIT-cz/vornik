package github

// GitHub #965 (github-app-channel design, "Phase 2b"): the weekly grooming
// job's provider calls. Every call goes through issueREST, the App's
// installation token, the redirect guard and the response size cap.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"vornik.io/vornik/internal/forge"
)

// issueHTTPError is a non-2xx answer from the issue API. Its text is the one
// issueREST always returned, so callers matching it are unaffected; RemoveLabel
// reads the status to treat a 404 as done.
type issueHTTPError struct{ status int }

func (e *issueHTTPError) Error() string {
	return fmt.Sprintf("forge/github: issue operation HTTP %d", e.status)
}

func isNotFound(err error) bool {
	var h *issueHTTPError
	return errors.As(err, &h) && h.status == http.StatusNotFound
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// AddComment posts body as the App. The daemon composes and checks body (the
// marker, the scan, the byte cap, the @ escape, the Art 50 notice); the
// provider adds the machine-readable AI mark, as for every publication.
func (p *Provider) AddComment(ctx context.Context, repo string, number int, body string) error {
	path, err := issuePath(repo, number)
	if err != nil {
		return err
	}
	if err := forge.ValidateCommentBody(body); err != nil {
		return err
	}
	_, err = p.issueREST(ctx, http.MethodPost, path+"/comments", map[string]string{"body": p.withMark(ctx, body)}, nil)
	return err
}

// MoveLabel adds to, then removes from, holding issueMu across both (round 9
// requirement 2). A from already gone (404) is done, so a repeated move is
// harmless. If the add lands and the remove fails, the issue carries both
// labels and the error says so; the next run's move repairs it.
func (p *Provider) MoveLabel(ctx context.Context, repo string, number int, from, to string) error {
	path, err := issuePath(repo, number)
	if err != nil {
		return err
	}
	if from == to {
		return fmt.Errorf("forge: invalid label move: from and to are both %q", from)
	}
	if err := forge.ValidateIssueLabels([]string{from, to}); err != nil {
		return fmt.Errorf("forge: invalid label move: %w", err)
	}
	p.issueMu.Lock()
	defer p.issueMu.Unlock()
	if _, err := p.issueREST(ctx, http.MethodPost, path+"/labels", map[string]any{"labels": []string{to}}, nil); err != nil {
		return err
	}
	if _, err := p.issueREST(ctx, http.MethodDelete, path+"/labels/"+url.PathEscape(from), nil, nil); err != nil && !isNotFound(err) {
		return fmt.Errorf("forge: added %q but could not remove %q (the issue carries both): %w", to, from, err)
	}
	return nil
}

var _ forge.BranchReader = (*Provider)(nil)

// RepoHost implements forge.BranchReader: github.com, or the host of a GitHub
// Enterprise installation.
func (p *Provider) RepoHost() string {
	u, err := url.Parse(p.apiBaseURL)
	if err != nil {
		return ""
	}
	if strings.Trim(u.Path, "/") != "" { // a GitHub Enterprise Server: https://host/api/v3
		return u.Host
	}
	return strings.TrimPrefix(u.Host, "api.")
}

// DefaultBranch implements forge.BranchReader.
func (p *Provider) DefaultBranch(ctx context.Context, repo string) (string, error) {
	if err := forge.ValidateIssueRepo(repo); err != nil {
		return "", err
	}
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	if _, err := p.issueREST(ctx, http.MethodGet, "/repos/"+repo, nil, &r); err != nil {
		return "", err
	}
	if r.DefaultBranch == "" {
		return "", fmt.Errorf("forge: repository reports no default branch")
	}
	return r.DefaultBranch, nil
}

// CompareCommit reads the default branch, the compare of sha against it, and
// sha's message: three reads through the App, no process start.
func (p *Provider) CompareCommit(ctx context.Context, repo, sha string) (forge.CommitEvidence, error) {
	if err := forge.ValidateIssueRepo(repo); err != nil {
		return forge.CommitEvidence{}, err
	}
	if !shaRe.MatchString(sha) {
		return forge.CommitEvidence{}, fmt.Errorf("forge: invalid commit sha")
	}
	branch, err := p.DefaultBranch(ctx, repo)
	if err != nil {
		return forge.CommitEvidence{}, err
	}
	ev := forge.CommitEvidence{DefaultBranch: branch}
	var cmp struct {
		Status string `json:"status"`
	}
	if _, err := p.issueREST(ctx, http.MethodGet, "/repos/"+repo+"/compare/"+url.PathEscape(branch)+"..."+sha, nil, &cmp); err != nil {
		return forge.CommitEvidence{}, err
	}
	ev.Status = cmp.Status
	var c struct {
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	if _, err := p.issueREST(ctx, http.MethodGet, "/repos/"+repo+"/commits/"+sha, nil, &c); err != nil {
		return forge.CommitEvidence{}, err
	}
	ev.Message = c.Commit.Message
	return ev, nil
}

// CloseIssueWithEvidence closes a shipped (completed) or obsolete
// (not_planned) issue with its evidence comment, posted once under its own
// marker. The comment text is the daemon's, already checked and carrying the
// Art 50 notice.
func (p *Provider) CloseIssueWithEvidence(ctx context.Context, repo string, number int, s forge.EvidenceClose) error {
	if _, err := issuePath(repo, number); err != nil {
		return err
	}
	marker, body, err := forge.EvidenceComment(repo, number, s)
	if err != nil {
		return err
	}
	p.issueMu.Lock()
	defer p.issueMu.Unlock()
	issue, err := p.getIssue(ctx, repo, number)
	if err != nil {
		return err
	}
	return p.commentOnceAndClose(ctx, repo, number, issue, marker, body, s.Reason, "grooming close", "grooming close")
}
