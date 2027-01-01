package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/memoryscope"
	"vornik.io/vornik/internal/persistence"
)

// A mission's task that works on an issue publishes its own worktree as a draft
// change request (GitHub #1260; missions design 10.15).

// missionWorkRef keeps the work of such a task after its worktree is removed.
// One ref per task: a later run replaces it. It is not under preserved/, which
// doctor reads as failed merges.
const missionWorkRef = "refs/vornik/mission/"

// missionJob is the job that creating the task stored, nil for any other task.
func missionJob(task *persistence.Task) *forge.ForgeJob {
	job, _ := MissionJob(task)
	return job
}

func isMissionJob(task *persistence.Task) bool { return missionJob(task) != nil }

// MissionJob returns the job of a mission's task. A job that a mission's task
// did not get from its own creation, or from the task it continues, is an error.
func MissionJob(task *persistence.Task) (*forge.ForgeJob, error) {
	if task == nil {
		return nil, nil
	}
	var p struct {
		ForgeJob json.RawMessage `json:"forge_job"`
		Context  struct {
			ForgeJob *forge.ForgeJob `json:"forge_job"`
		} `json:"context"`
	}
	if json.Unmarshal(task.Payload, &p) != nil {
		return nil, nil // no job of any kind can be read from it
	}
	job, ofMission := p.Context.ForgeJob, task.MissionID != nil
	if !ofMission && (job == nil || job.Kind != forge.KindMission) {
		return nil, nil // a job of the webhook, the channel or the backlog
	}
	if job == nil && p.ForgeJob == nil {
		return nil, nil
	}
	continues := task.CreationSource == persistence.TaskCreationSourceCheckpoint
	switch {
	case !ofMission:
		return nil, errors.New("a change request of kind mission needs a mission's task")
	case p.ForgeJob != nil || job.Kind != forge.KindMission:
		return nil, errors.New("a mission's task takes only the job it was created with")
	case task.ParentTaskID != nil && !continues:
		return nil, errors.New("only the task that a mission created for the issue may publish it")
	}
	return job, nil
}

// startCommit is where the task's worktree starts. A mission's task starts at
// the work it already did, or at that of the task it continues, or else at the
// default branch as origin has it now; a round at the draft it is to work on. The caller holds the project's lock.
func (e *Executor) startCommit(ctx context.Context, projectDir string, task *persistence.Task) (string, error) {
	job := missionJob(task)
	if job == nil {
		return worktreeBase(task), nil
	}
	if strings.TrimSpace(job.DefaultBranch) == "" {
		return "", errors.New("the job names no default branch")
	}
	if out, err := gitExec.combined(ctx, "-C", projectDir, "fetch", "origin", job.DefaultBranch); err != nil {
		return "", fmt.Errorf("git fetch origin %s: %w: %s", job.DefaultBranch, err, strings.TrimSpace(string(out)))
	}
	own := []string{missionWorkRef + task.ID}
	if task.ParentTaskID != nil {
		own = append(own, missionWorkRef+*task.ParentTaskID)
	}
	for _, ref := range own {
		if sha := revParseCommit(ctx, projectDir, ref); sha != "" {
			return sha, nil
		}
	}
	if job.IsRound() {
		return draftHead(ctx, projectDir, job)
	}
	if sha := revParseCommit(ctx, projectDir, "refs/remotes/origin/"+job.DefaultBranch); sha != "" {
		return sha, nil
	}
	return "", fmt.Errorf("origin/%s names no commit", job.DefaultBranch)
}

// draftHead is the commit a round starts at (GitHub #1344, missions design
// 10.24), when it still is the head of the draft's branch.
func draftHead(ctx context.Context, projectDir string, job *forge.ForgeJob) (string, error) {
	ref := "refs/remotes/origin/" + job.Branch
	if out, err := gitExec.combined(ctx, "-C", projectDir, "fetch", "origin", "+refs/heads/"+job.Branch+":"+ref); err != nil {
		return "", fmt.Errorf("git fetch origin %s: %w: %s", job.Branch, err, strings.TrimSpace(string(out)))
	}
	sha := revParseCommit(ctx, projectDir, ref)
	if sha == "" || sha != job.HeadSHA {
		return "", fmt.Errorf("somebody pushed to %s after this task was created: it is at %q, not at %s", job.Branch, sha, job.HeadSHA)
	}
	return sha, nil
}

// taskBaseBranch is what a task's own changes are measured against. The clone
// is not refreshed for a mission's job, so its HEAD can lack commits of others
// that the job started with.
func taskBaseBranch(task *persistence.Task) string {
	switch job := missionJob(task); {
	case job == nil:
		return "HEAD"
	case job.IsRound():
		return job.HeadSHA
	default:
		return "refs/remotes/origin/" + job.DefaultBranch
	}
}

// earlierWorkNotOn is the job's default branch when base, where the task's
// worktree starts, has commits that branch lacks, else "". When git cannot
// count them it assumes there are some: the block only asks for a check.
func (e *Executor) earlierWorkNotOn(ctx context.Context, projectDir, base string, task *persistence.Task) string {
	job := missionJob(task)
	if job == nil {
		return ""
	}
	out, err := gitExec.output(ctx, "-C", projectDir, "rev-list", "--count", "refs/remotes/origin/"+job.DefaultBranch+".."+base)
	if err != nil {
		e.logger.Warn().Err(err).Str("task_id", task.ID).Str("project_dir", projectDir).
			Msg("the commits of the task's earlier work could not be counted; its steps are told there is some")
	} else if strings.TrimSpace(string(out)) == "0" {
		return ""
	}
	return job.DefaultBranch
}

// earlierWorkBlock tells an agent step whose work it is looking at.
func earlierWorkBlock(branch string) string {
	return "## EARLIER_WORK\n\nThe project folder holds changes that an earlier run of this task, the task it " +
		"continues, or the task that opened the draft it works on, made. Their commits are not on " + branch + ". Do not report them as something the project already " +
		"has, unless you compared with origin/" + branch + " and found the same change there. Otherwise check them, and " +
		"continue or correct them."
}

// keepMissionWork commits what the task left in its worktree, with the message or
// the usual one when it is "", and pins it.
func keepMissionWork(ctx context.Context, projectDir, worktreeDir, taskID, message string, logger zerolog.Logger) error {
	if err := commitLeftoverChanges(ctx, worktreeDir, taskID, message, logger); err != nil {
		return fmt.Errorf("commit the task's leftover work: %w", err)
	}
	sha := revParseCommit(ctx, worktreeDir, "HEAD")
	if sha == "" {
		return errors.New("the task's worktree has no commit")
	}
	if out, err := gitExec.combined(ctx, "-C", projectDir, "update-ref", missionWorkRef+taskID, sha); err != nil {
		return fmt.Errorf("pin the task's work: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// pruneMissionWork deletes the refs whose commit is older than the retention of
// preserved work. The project's lock or a stopped executor keeps tasks away.
func pruneMissionWork(ctx context.Context, projectDir string, now time.Time, logger zerolog.Logger) {
	out, err := gitExec.output(ctx, "-C", projectDir, "rev-parse", "--symbolic", "--glob="+missionWorkRef+"*")
	if err != nil {
		logger.Warn().Err(err).Str("project_dir", projectDir).Msg("kept mission work could not be listed")
		return
	}
	for _, ref := range strings.Fields(string(out)) {
		if !strings.HasPrefix(ref, missionWorkRef) {
			continue
		}
		made, err := gitExec.output(ctx, "-C", projectDir, "log", "-1", "--format=%ct", ref)
		seconds, badTime := strconv.ParseInt(strings.TrimSpace(string(made)), 10, 64)
		if err != nil || badTime != nil || now.Sub(time.Unix(seconds, 0)) <= PreservedWorkRetention {
			continue
		}
		if _, err := gitExec.combined(ctx, "-C", projectDir, "update-ref", "-d", ref); err != nil {
			logger.Warn().Err(err).Str("ref", ref).Msg("kept mission work past its retention could not be deleted")
		}
	}
}

// CloneOrigin is the address the clone fetches from and pushes to, as
// host/owner/repository. git lets the two differ and lets a push go to several
// places; then it is all of them joined, which names no repository.
func CloneOrigin(ctx context.Context, projectDir string) (string, error) {
	var found []string
	for _, push := range [][]string{nil, {"--push"}} {
		out, err := gitExec.output(ctx, append(append([]string{"-C", projectDir, "remote", "get-url", "--all"}, push...), "origin")...)
		if err != nil {
			return "", fmt.Errorf("read the clone's origin: %w", err)
		}
		for _, address := range strings.Fields(string(out)) {
			if address, err = repositoryAt(address); err != nil {
				return "", err
			}
			if !slices.Contains(found, address) {
				found = append(found, address)
			}
		}
	}
	return strings.Join(found, " and "), nil
}

// repositoryAt is a git address as host/owner/repository. It decides where the
// forge's token may go, so it refuses what git could read otherwise: in
// "https://evil.example?@github.com/o/r" the host is evil.example.
func repositoryAt(address string) (string, error) {
	if !strings.Contains(address, "://") {
		return memoryscope.NormalizeRemote(strings.TrimSuffix(address, "/")), nil // user@host:path or a folder
	}
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "ssh") || u.Host == "" || strings.ContainsAny(address, "?#\\%") {
		// The address may hold a password, so the message does not repeat it.
		return "", errors.New("the clone's origin is not a plain https:// or ssh:// address")
	}
	return u.Host + "/" + strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git"), nil
}

// MissionWork is what a mission's task has to publish: the clone, the commit of
// the task's worktree, and the address the clone pushes to.
func (e *Executor) MissionWork(ctx context.Context, task *persistence.Task, message string) (projectDir, sha, origin string, err error) {
	if e.config.ProjectWorkspacePath == "" {
		return "", "", "", errors.New("no project workspace is configured")
	}
	projectDir = filepath.Join(e.config.ProjectWorkspacePath, task.ProjectID)
	unlock := e.wsLock().Lock(task.ProjectID)
	defer unlock()
	if err := keepMissionWork(ctx, projectDir, worktreePath(projectDir, task.ID), task.ID, message, e.logger); err != nil {
		return "", "", "", err
	}
	if origin, err = CloneOrigin(ctx, projectDir); err != nil {
		return "", "", "", err
	}
	return projectDir, revParseCommit(ctx, projectDir, missionWorkRef+task.ID), origin, nil
}
