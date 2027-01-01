package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
)

// A mission's round on a draft it opened (GitHub #1344; missions design 10.24).

// addToDraft pushes the round's commits to the draft's branch and leaves one
// comment. Execute has run every check that opening a draft has, the gate last.
func (h *OpenChangeRequestHandler) addToDraft(ctx context.Context, in executor.SystemStepInput, job forgeapi.ForgeJob,
	provider forgeapi.ForgeProvider, gitDir, sha, comment string, commits int) (executor.SystemStepResult, error) {
	reader, ok := provider.(forgeapi.DraftReader)
	if !ok {
		return executor.SystemStepResult{}, fmt.Errorf("%s: a mission cannot work on drafts of this forge (%s)", h.Name(), provider.Name())
	}
	const undo = "take the attached patch over yourself, or undo that and answer to publish the same work. To have the mission go on from there, cancel this task and ask for a new round"
	// The clone's ref of the branch has the round's commits only after a push.
	ref := "refs/remotes/origin/" + job.Branch
	missing, err := gitOutput(ctx, gitDir, "rev-list", "--max-count=1", sha, "^"+ref)
	pushed := err == nil && len(missing) == 0
	stop := func(why, remediation string) (executor.SystemStepResult, error) {
		if pushed {
			return parked(executor.PublishBlockedSignal{
				Reason:      fmt.Sprintf("The commits are on draft #%d of %s, but the comment about them was not posted: %s.", job.Number, job.Repo, why),
				Remediation: "answer to let the task try the comment again, or cancel the task: the commits stay",
				StepOnly:    true,
			}), nil
		}
		return h.parkWithPatch(ctx, in, job.HeadSHA, sha, gitDir, job.Branch, executor.PublishBlockedSignal{
			Reason: fmt.Sprintf("Nothing was pushed to draft #%d of %s: %s.", job.Number, job.Repo, why), Remediation: remediation, StepOnly: true}), nil
	}
	cr, err := reader.ReadChangeRequest(ctx, job.Repo, job.Number)
	if err != nil {
		return stop("it could not be read: "+err.Error(), "answer to let the task try again")
	}
	if why := cr.NotWorkable(job.Branch); why != "" {
		return stop(why, undo)
	}
	own, err := ownCommits(ctx, gitDir, job.HeadSHA, sha)
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("%s: list the round's commits: %w", h.Name(), err)
	}
	if !pushed && cr.HeadSHA != job.HeadSHA && !slices.Contains(own, cr.HeadSHA) {
		return stop(fmt.Sprintf("somebody else changed its branch, which is now at %.12s", cr.HeadSHA), undo)
	}
	if !pushed && cr.HeadSHA != sha { // else an earlier try of this step pushed it
		if err := provider.PushBranch(ctx, gitDir, job.Repo, job.Branch, sha); err != nil {
			if rejected, ok := forgeapi.AsPushRejected(err); ok {
				return stop(fmt.Sprintf("the forge refused the push (%s). %s", rejected.Kind, rejected.Output), rejected.Kind.Remediation())
			}
			return executor.SystemStepResult{}, fmt.Errorf("%s: push branch %s: %w", h.Name(), job.Branch, err)
		}
		// Only a later try of this step reads it, so a failure costs its wording.
		_, _ = gitOutput(ctx, gitDir, "update-ref", ref, sha)
	}
	if err := provider.PostComment(ctx, job.Repo, job.Number, aidisclosure.WithFooter(comment, h.disclosure.PublicationNotice())); err != nil {
		// The commits are there: failing would spend the task's work again.
		return parked(executor.PublishBlockedSignal{
			Reason:      fmt.Sprintf("The commits are on draft #%d of %s, but the comment about them could not be posted: %v", job.Number, job.Repo, err),
			Remediation: "answer to let the task try the comment again",
			StepOnly:    true,
		}), nil
	}
	out, err := json.Marshal(openResult{CRURL: cr.URL, Branch: job.Branch, State: "updated", Base: job.HeadSHA, SHA: sha, GitDir: gitDir, Commits: commits, CountOK: true})
	if err != nil {
		return executor.SystemStepResult{}, err
	}
	return executor.SystemStepResult{Result: out}, nil
}

// ownCommits are the commits of sha that from lacks: what a push would add. A
// head among them loses nothing by the push.
func ownCommits(ctx context.Context, gitDir, from, sha string) ([]string, error) {
	out, err := gitOutput(ctx, gitDir, "rev-list", from+".."+sha)
	return strings.Fields(string(out)), err
}
