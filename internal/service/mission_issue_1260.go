package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// A mission's task that works on an issue (GitHub #1260; missions design 10.15).

const openChangeRequestStep = "forge.open_change_request"

type forgeResolver func(context.Context, string) (forge.ForgeProvider, error)

// missionForge is a forge whose issues a mission can work on.
type missionForge interface {
	forge.ForgeProvider
	forge.IssueReader
	forge.BranchReader
}

// missionRepo is the one repository a mission of the project may take issues
// of, for a task as for the list. The model reads the error.
func missionRepo(ctx context.Context, workspace string, resolve forgeResolver, project *registry.Project) (missionForge, string, error) {
	if !project.Forge.Issues.OpenChangeRequests {
		return nil, "", errors.New("this project does not let a mission work on issues (forge.issues.open_change_requests)")
	}
	resolved, err := resolve(ctx, project.ID)
	if err != nil {
		return nil, "", errors.New("the project's forge is not configured")
	}
	provider, ok := resolved.(missionForge)
	if !ok {
		return nil, "", fmt.Errorf("a mission cannot work on issues or drafts of this forge (%s)", resolved.Name())
	}
	origin, err := executor.CloneOrigin(ctx, filepath.Join(workspace, project.ID))
	if err != nil {
		return nil, "", errors.New("the origin of the project's clone could not be read")
	}
	repo := project.ChangeRequestRepo(provider.RepoHost(), origin)
	if repo == "" {
		return nil, "", fmt.Errorf("the project's clone does not fetch from and push to one repository of forge.issues.repos, but to %s", origin)
	}
	return provider, repo, nil
}

// missionIssue reads the issue and returns the job of the task that is to work
// on it. The model reads the error.
func (c *Container) missionIssue(workspace string, resolve forgeResolver) func(context.Context, *registry.Project, string, int) (*forge.ForgeJob, error) {
	return func(ctx context.Context, project *registry.Project, workflowID string, number int) (*forge.ForgeJob, error) {
		provider, repo, err := missionRepo(ctx, workspace, resolve, project)
		if err != nil {
			return nil, err
		}
		if !publishes(c.Registry.GetWorkflow(workflowID)) {
			return nil, fmt.Errorf("the workflow %s has no step %s, so its work would go nowhere", workflowID, openChangeRequestStep)
		}
		issue, err := provider.GetIssue(ctx, repo, number)
		if err != nil {
			return nil, fmt.Errorf("issue %d of %s could not be read: %w", number, repo, err)
		}
		if why := missions.IssueRefusal(issue); why != "" {
			return nil, fmt.Errorf("issue %d is %s", number, why)
		}
		branch, err := provider.DefaultBranch(ctx, repo)
		if err != nil {
			return nil, fmt.Errorf("the default branch of %s could not be read: %w", repo, err)
		}
		return &forge.ForgeJob{Kind: forge.KindMission, Provider: provider.Name(), Repo: repo, Number: number,
			Title: issue.Title, Body: issue.Body, DefaultBranch: branch}, nil
	}
}

// missionDraft returns the forge that can say what is open on a draft, and the
// repository a mission's drafts are in (GitHub #1344; missions design 10.24).
func (c *Container) missionDraft(workspace string, resolve forgeResolver) func(context.Context, *registry.Project, string) (forge.DraftReader, string, error) {
	return func(ctx context.Context, project *registry.Project, workflowID string) (forge.DraftReader, string, error) {
		provider, repo, err := missionRepo(ctx, workspace, resolve, project)
		if err != nil {
			return nil, "", err
		}
		reader, ok := provider.(forge.DraftReader)
		if !ok {
			return nil, "", fmt.Errorf("a mission cannot work on drafts of this forge (%s)", provider.Name())
		}
		if !publishes(c.Registry.GetWorkflow(workflowID)) {
			return nil, "", fmt.Errorf("the workflow %s has no step %s, so its work would go nowhere", workflowID, openChangeRequestStep)
		}
		return reader, repo, nil
	}
}

// missionIssues reads one page of the open issues, the oldest first (GitHub
// #1332; missions design 10.21). What a mission may take of them is decided by
// missions.IssueRefusal, as in missionIssue.
func missionIssues(workspace string, resolve forgeResolver) func(context.Context, *registry.Project, int) (string, forge.IssueList, error) {
	return func(ctx context.Context, project *registry.Project, page int) (string, forge.IssueList, error) {
		provider, repo, err := missionRepo(ctx, workspace, resolve, project)
		if err != nil {
			return "", forge.IssueList{}, err
		}
		list, err := provider.ListIssues(ctx, repo, forge.IssueFilter{State: "open", Sort: "created", Direction: "asc", Page: page})
		if err != nil {
			return "", forge.IssueList{}, fmt.Errorf("the issues of %s could not be read: %w", repo, err)
		}
		return repo, list, nil
	}
}

func publishes(w *registry.Workflow) bool {
	if w == nil {
		return false
	}
	for _, step := range w.Steps {
		if step.Type == "system" && step.Handler == openChangeRequestStep {
			return true
		}
	}
	return false
}

// missionPublisher serves the publishing step. The executor is built after the
// step's handler, so it is looked up when the step runs.
type missionPublisher struct{ c *Container }

func (p missionPublisher) MissionWork(ctx context.Context, task *persistence.Task, message string) (string, string, string, error) {
	if p.c.Executor == nil {
		return "", "", "", errors.New("the executor is not running")
	}
	return p.c.Executor.MissionWork(ctx, task, message)
}

func (p missionPublisher) ChangeRequestRepo(projectID, host, origin string) string {
	return p.c.Registry.GetProject(projectID).ChangeRequestRepo(host, origin)
}
