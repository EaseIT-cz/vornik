package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"vornik.io/vornik/internal/forge"
)

// The weekly grooming on GitLab's issues (GitHub #1137,
// forge-provider-design.md §10.5b).

var _ forge.IssueGroomer = (*Provider)(nil)

// labelScope is a label up to its last "::", or "" when it has none.
func labelScope(label string) string {
	return label[:strings.LastIndex(label, "::")+1]
}

// noSibling refuses to write each of labels beside another one of its scope:
// GitLab (Premium) would take one off, which no list of the project allows. Two
// scopes that differ only in case count as one: its documentation does not say.
func noSibling(labels, others []string) error {
	for _, l := range labels {
		scope := labelScope(l)
		if scope != "" && slices.ContainsFunc(others, func(o string) bool { return o != l && strings.EqualFold(labelScope(o), scope) }) {
			return forge.ErrLabelScope
		}
	}
	return nil
}

// MoveLabel implements forge.IssueGroomer in one request.
func (p *Provider) MoveLabel(ctx context.Context, repo string, number int, from, to string) error {
	if from == to {
		return fmt.Errorf("forge: invalid label move: from and to are both %q", from)
	}
	if err := validLabels([]string{from, to}); err != nil {
		return fmt.Errorf("forge: invalid label move: %w", err)
	}
	p.issueMu.Lock()
	defer p.issueMu.Unlock()
	issue, err := p.readIssue(ctx, repo, number)
	if err != nil {
		return err
	}
	others := slices.DeleteFunc(slices.Clone(issue.Labels), func(l string) bool { return l == from })
	if len(others) == len(issue.Labels) && slices.Contains(others, to) {
		return nil // moved already
	}
	if err := noSibling([]string{to}, others); err != nil {
		return err
	}
	return p.updateIssue(ctx, "move label", repo, number, map[string]string{"add_labels": to, "remove_labels": from})
}

var commitSHA = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// CompareCommit implements forge.IssueGroomer. The status is "behind" for a
// commit on the default branch and "diverged" for every other.
func (p *Provider) CompareCommit(ctx context.Context, repo, sha string) (forge.CommitEvidence, error) {
	var ev forge.CommitEvidence
	if !commitSHA.MatchString(sha) {
		return ev, errors.New("forge: invalid commit sha")
	}
	branch, err := p.DefaultBranch(ctx, repo)
	if err != nil {
		return ev, err
	}
	var commit, base struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	}
	if _, err := p.get(ctx, "read commit", projectPath(repo)+"/repository/commits/"+sha, nil, &commit); err != nil {
		return ev, err
	}
	// GitLab takes the name of a branch or tag here too.
	if !strings.HasPrefix(commit.ID, sha) {
		return ev, errors.New("forge: no such commit")
	}
	if _, err := p.get(ctx, "merge base", projectPath(repo)+"/repository/merge_base", url.Values{"refs[]": {branch, commit.ID}}, &base); err != nil {
		return ev, err
	}
	ev = forge.CommitEvidence{DefaultBranch: branch, Status: "diverged", Message: commit.Message}
	if base.ID == commit.ID {
		ev.Status = "behind"
	}
	return ev, nil
}

// CloseIssueWithEvidence implements forge.IssueGroomer. GitLab keeps no reason
// for closing, so the comment says it.
func (p *Provider) CloseIssueWithEvidence(ctx context.Context, repo string, number int, s forge.EvidenceClose) error {
	reason := "Closed as completed."
	if s.Reason == forge.CloseNotPlanned {
		reason = "Closed as not planned."
	}
	marker, _, err := forge.EvidenceComment(repo, number, s)
	if err != nil {
		return err
	}
	p.issueMu.Lock()
	defer p.issueMu.Unlock()
	issue, err := p.readIssue(ctx, repo, number)
	if err != nil {
		return err
	}
	return p.commentOnceAndClose(ctx, repo, number, issue, marker, marker+"\n"+reason+"\n\n"+s.Comment, "grooming close")
}
