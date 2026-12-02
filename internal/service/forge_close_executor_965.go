package service

// GitHub #965 (github-app-channel design, "Phase 2b", "The executor"): the
// daemon-side executor of an approved forge.close_issue broker-action row.
// The worker gives it the claimed row under broker.action_timeout and
// classifies its result; this file decides only the close itself.

import (
	"context"
	"encoding/json"
	"fmt"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/brokeractions"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// forgeCloseTool is the daemon tool a grooming close row names.
const forgeCloseTool = registry.DaemonToolForgeCloseIssue

// forgeCloseArgs are one staged close, validated when it was staged.
type forgeCloseArgs struct {
	Repo        string `json:"repo"`
	Issue       int    `json:"issue"`
	Reason      string `json:"reason"` // completed, not_planned or duplicate
	DuplicateOf int    `json:"duplicate_of,omitempty"`
	Sha         string `json:"sha,omitempty"`
	Comment     string `json:"comment"`
}

type forgeCloseExecutor struct {
	project  func(id string) *registry.Project
	provider func(ctx context.Context, projectID string) (forge.ForgeProvider, error)
	notice   func() aidisclosure.Notice
}

var _ brokeractions.Executor = (*forgeCloseExecutor)(nil)

// Recheck reads the project's close_batches_enabled at call time, in place of
// the broker-write declaration a daemon tool does not have.
func (x *forgeCloseExecutor) Recheck(a *persistence.BrokerAction) (string, string) {
	p := x.project(a.ProjectID)
	if p == nil {
		return brokeractions.RefusedCloseBatchesOff, "the project is no longer loaded"
	}
	if !p.Forge.Issues.CloseBatchesEnabled {
		return brokeractions.RefusedCloseBatchesOff, "forge.issues.close_batches_enabled is off"
	}
	return "", ""
}

// notSent marks a refusal before anything reached the forge, so the worker's
// classify records it pre_send_error, never unknown (round 9 requirement 6).
func notSent(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{mcp.ErrNotSent}, args...)...)
}

// Execute reads the issue, skips one already closed, and closes the rest by
// reason: a duplicate through CloseIssue, a shipped or obsolete issue through
// CloseIssueWithEvidence with the Art 50 notice on its comment.
func (x *forgeCloseExecutor) Execute(ctx context.Context, a *persistence.BrokerAction) (string, bool, error) {
	var args forgeCloseArgs
	if err := json.Unmarshal(a.ArgsJSON, &args); err != nil {
		return "", false, notSent("stored arguments do not decode")
	}
	p := x.project(a.ProjectID)
	if p == nil || !p.ForgeIssueRepoAllowed(args.Repo) {
		return "", false, notSent("repository %s is no longer in the project's scope", args.Repo)
	}
	prov, err := x.provider(ctx, a.ProjectID)
	if err != nil {
		return "", false, notSent("forge provider unavailable")
	}
	reader, okR := prov.(forge.IssueReader)
	writer, okW := prov.(forge.IssueWriter)
	groomer, okG := prov.(forge.IssueGroomer)
	if !okR || !okW || !okG {
		return "", false, notSent("the forge provider cannot close issues")
	}
	issue, err := reader.GetIssue(ctx, args.Repo, args.Issue)
	if err != nil {
		return "", false, notSent("issue #%d could not be read: %v", args.Issue, err)
	}
	if issue.State == "closed" {
		return fmt.Sprintf("skipped: #%d was already closed", args.Issue), false, nil
	}
	notice := x.notice()
	if notice.Text == "" {
		notice = (*aidisclosure.Service)(nil).PublicationNotice()
	}
	switch args.Reason {
	case "duplicate":
		err = writer.CloseIssue(ctx, args.Repo, args.Issue, forge.CloseIssueSpec{DuplicateOf: args.DuplicateOf, Explanation: args.Comment, Notice: notice})
	case forge.CloseCompleted, forge.CloseNotPlanned:
		err = groomer.CloseIssueWithEvidence(ctx, args.Repo, args.Issue, forge.EvidenceClose{
			Reason: args.Reason, Comment: aidisclosure.WithFooter(args.Comment, notice), Key: a.ActionID})
	default:
		return "", false, notSent("close reason %q is not one this executor runs", args.Reason)
	}
	if err != nil {
		return "", false, err
	}
	return fmt.Sprintf("closed #%d (%s)", args.Issue, args.Reason), false, nil
}

// newForgeCloseExecutor wires the executor to the live registry, the forge
// resolver and the disclosure service.
func (c *Container) newForgeCloseExecutor() *forgeCloseExecutor {
	resolver := c.newForgeResolver()
	if resolver == nil {
		return nil
	}
	return &forgeCloseExecutor{
		project: func(id string) *registry.Project {
			if c.Registry == nil {
				return nil
			}
			return c.Registry.GetProject(id)
		},
		provider: resolver.ForgeProvider,
		notice: func() aidisclosure.Notice {
			if c.AIDisclosure == nil {
				return aidisclosure.Notice{}
			}
			return c.AIDisclosure.PublicationNotice()
		},
	}
}
