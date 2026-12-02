package service

// GitHub #965 (github-app-channel design, "Phase 2b", "The executor" and
// round 9 requirements 1, 3 and 6): the daemon-side executor of an approved
// forge.close_issue row.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/brokeractions"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

type closeExecProvider struct {
	forge.ForgeProvider
	state    string
	readErr  error
	dupCalls []forge.CloseIssueSpec
	evCalls  []forge.EvidenceClose
}

func (p *closeExecProvider) ListIssues(context.Context, string, forge.IssueFilter) (forge.IssueList, error) {
	return forge.IssueList{}, nil
}
func (p *closeExecProvider) GetIssue(_ context.Context, _ string, n int) (forge.Issue, error) {
	return forge.Issue{Number: n, State: p.state}, p.readErr
}
func (p *closeExecProvider) ListLabels(context.Context, string) (forge.LabelList, error) {
	return forge.LabelList{}, nil
}
func (p *closeExecProvider) VerifyIssueAccess(context.Context, bool) error          { return nil }
func (p *closeExecProvider) AddLabels(context.Context, string, int, []string) error { return nil }
func (p *closeExecProvider) SetLabels(context.Context, string, int, []string) error { return nil }
func (p *closeExecProvider) CloseIssue(_ context.Context, _ string, _ int, s forge.CloseIssueSpec) error {
	p.dupCalls = append(p.dupCalls, s)
	return nil
}
func (p *closeExecProvider) AddComment(context.Context, string, int, string) error { return nil }
func (p *closeExecProvider) MoveLabel(context.Context, string, int, string, string) error {
	return nil
}
func (p *closeExecProvider) CompareCommit(context.Context, string, string) (forge.CommitEvidence, error) {
	return forge.CommitEvidence{}, nil
}
func (p *closeExecProvider) CloseIssueWithEvidence(_ context.Context, _ string, _ int, s forge.EvidenceClose) error {
	p.evCalls = append(p.evCalls, s)
	return nil
}

func closeExec(t *testing.T, prov *closeExecProvider, enabled bool) *forgeCloseExecutor {
	t.Helper()
	p := &registry.Project{ID: "hk", Forge: registry.ProjectForge{Provider: "github", GitHub: registry.ProjectGitHub{Repo: "o/r"},
		Issues: registry.ProjectForgeIssues{CloseBatchesEnabled: enabled, MaxCloseProposalsPerRun: 5}}}
	return &forgeCloseExecutor{
		project: func(id string) *registry.Project {
			if id == "hk" {
				return p
			}
			return nil
		},
		provider: func(context.Context, string) (forge.ForgeProvider, error) { return prov, nil },
		notice:   func() aidisclosure.Notice { return aidisclosure.Notice{} },
	}
}

func closeRow(args string) *persistence.BrokerAction {
	return &persistence.BrokerAction{ActionID: "act-9", ProjectID: "hk", Tool: forgeCloseTool, ArgsJSON: []byte(args)}
}

func TestForgeCloseExecutor965_Recheck(t *testing.T) {
	if code, _ := closeExec(t, &closeExecProvider{}, false).Recheck(closeRow(`{}`)); code != brokeractions.RefusedCloseBatchesOff {
		t.Fatalf("close_batches_enabled off must refuse with close_batches_off, got %q", code)
	}
	if code, _ := closeExec(t, &closeExecProvider{}, true).Recheck(closeRow(`{}`)); code != "" {
		t.Fatalf("enabled: got %q", code)
	}
	gone := closeRow(`{}`)
	gone.ProjectID = "removed"
	if code, _ := closeExec(t, &closeExecProvider{}, true).Recheck(gone); code != brokeractions.RefusedCloseBatchesOff {
		t.Fatalf("a project no longer loaded must refuse, got %q", code)
	}
}

func TestForgeCloseExecutor965_ClosesByReason(t *testing.T) {
	prov := &closeExecProvider{state: "open"}
	ex := closeExec(t, prov, true)
	if _, isErr, err := ex.Execute(context.Background(), closeRow(`{"repo":"o/r","issue":5,"reason":"completed","sha":"abc1234","comment":"Shipped in abc1234."}`)); err != nil || isErr {
		t.Fatal(err)
	}
	if len(prov.evCalls) != 1 || prov.evCalls[0].Reason != forge.CloseCompleted || prov.evCalls[0].Key != "act-9" {
		t.Fatalf("evidence closes %+v", prov.evCalls)
	}
	if !strings.Contains(prov.evCalls[0].Comment, "Shipped in abc1234.") || !strings.Contains(prov.evCalls[0].Comment, (*aidisclosure.Service)(nil).PublicationNotice().Text) {
		t.Fatalf("the evidence comment must carry the Art 50 notice: %q", prov.evCalls[0].Comment)
	}
	if _, _, err := ex.Execute(context.Background(), closeRow(`{"repo":"o/r","issue":6,"reason":"duplicate","duplicate_of":5,"comment":"Same as #5."}`)); err != nil {
		t.Fatal(err)
	}
	if len(prov.dupCalls) != 1 || prov.dupCalls[0].DuplicateOf != 5 {
		t.Fatalf("a duplicate uses CloseIssue: %+v", prov.dupCalls)
	}
}

func TestForgeCloseExecutor965_SkipsClosedAndRefusesBeforeSending(t *testing.T) {
	prov := &closeExecProvider{state: "closed"}
	text, isErr, err := closeExec(t, prov, true).Execute(context.Background(), closeRow(`{"repo":"o/r","issue":5,"reason":"completed","comment":"x"}`))
	if err != nil || isErr || !strings.Contains(text, "skipped") || len(prov.evCalls) != 0 {
		t.Fatalf("an issue closed since the proposal is skipped: %q %v %v", text, isErr, err)
	}
	// Requirement 6: a failed pre-call read sends nothing and classifies as
	// pre_send_error (mcp.ErrNotSent), never unknown.
	prov = &closeExecProvider{readErr: errors.New("HTTP 502")}
	_, _, err = closeExec(t, prov, true).Execute(context.Background(), closeRow(`{"repo":"o/r","issue":5,"reason":"completed","comment":"x"}`))
	if !errors.Is(err, mcp.ErrNotSent) || len(prov.evCalls) != 0 {
		t.Fatalf("a failed read must be not-sent: %v", err)
	}
	// A repo the project no longer scopes is not sent either.
	prov = &closeExecProvider{state: "open"}
	_, _, err = closeExec(t, prov, true).Execute(context.Background(), closeRow(`{"repo":"o/other","issue":5,"reason":"completed","comment":"x"}`))
	if !errors.Is(err, mcp.ErrNotSent) || len(prov.evCalls) != 0 {
		t.Fatalf("an out-of-scope repo must be not-sent: %v", err)
	}
}
