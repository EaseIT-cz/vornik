package github

import (
	"context"
	"fmt"
	"net/http"

	"vornik.io/vornik/internal/forge"
)

// PrependCustomerLine writes the customer line first on an issue that has
// none (GitHub #1180; github-app-channel design, amendment 2026-12-19). It
// reads the full body itself, because GetIssue clips it, and refuses with
// forge.ErrCustomerLinePresent when any line of the body is already a
// customer line. The rest of the body is written back unchanged. A person's
// edit landing between the read and the write is lost: the window is one
// round trip, under the provider's issue lock.
func (p *Provider) PrependCustomerLine(ctx context.Context, repo string, number int, line, notice string) error {
	if err := forge.ValidateCustomerLine(line); err != nil {
		return err
	}
	path, err := issuePath(repo, number)
	if err != nil {
		return err
	}
	p.issueMu.Lock()
	defer p.issueMu.Unlock()
	var v issueJSON
	if _, err = p.issueREST(ctx, http.MethodGet, path, nil, &v); err != nil {
		return err
	}
	if len(v.PullRequest) > 0 && string(v.PullRequest) != "null" {
		return fmt.Errorf("forge: pull requests are not issues")
	}
	if v.Number != number {
		return fmt.Errorf("forge: issue identity mismatch")
	}
	if forge.HasCustomerLine(v.Body) {
		return forge.ErrCustomerLinePresent
	}
	// The machine-readable mark signs the AI-written text only (the line and
	// its notice), not the person's body below it (Art 50(2); #1180).
	head := p.withMark(ctx, forge.CustomerLineText(line, notice))
	_, err = p.issueREST(ctx, http.MethodPatch, path, map[string]string{"body": forge.WithCustomerLine(v.Body, head)}, nil)
	return err
}

var _ forge.CustomerLiner = (*Provider)(nil)
