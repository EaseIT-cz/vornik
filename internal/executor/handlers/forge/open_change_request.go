package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
)

// OpenChangeRequestHandler implements the "forge.open_change_request" system
// step: push the task's committed branch and open a pull/merge request. End-to-
// end idempotent — the branch name is deterministic, PushBranch no-ops when the
// remote already matches, and OpenChangeRequest returns the existing CR — so a
// retry after a crash or a duplicate webhook delivery never opens a second CR.
type OpenChangeRequestHandler struct {
	resolver ProviderResolver
	source   PublishSource
	// store attaches the mail-in patch when a push is rejected. Optional:
	// nil disables the artifact (the task still parks with the reason).
	store ArtifactStore
	// taint is the untrusted-content review gate consulted BEFORE the branch is
	// pushed (taint-lineage-tracking §4.5). Optional: nil disables the check
	// (feature off / not wired), and the write proceeds unchanged.
	taint TaintGate
	// disclosure supplies the Art 50(1) notice carried by the pull-request body.
	// REQUIRED — see NewOpenChangeRequestHandler.
	disclosure Discloser
	// mission serves the jobs of a mission's tasks; nil refuses them.
	mission MissionPublisher
	// detector scans a description before it is published (GitHub #1300).
	detector secrets.Detector
	// usage lets a mission's draft name the models that worked on it (GitHub #1306).
	usage executor.ModelUsageReader
}

// MissionPublisher hands over what a mission's task made (GitHub #1260;
// missions design 10.15).
type MissionPublisher interface {
	// MissionWork returns the clone, the commit of the task's own worktree and
	// the address the clone fetches from and pushes to (executor.CloneOrigin).
	// What is not committed yet gets the message, or the usual one when it is "".
	MissionWork(ctx context.Context, task *persistence.Task, message string) (gitDir, sha, origin string, err error)
	// ChangeRequestRepo is the repository at origin when the project lets its
	// missions open a change request there now and it is on the forge's host, or "".
	ChangeRequestRepo(projectID, host, origin string) string
}

// WithMissions lets the step serve the jobs of missions' tasks.
func (h *OpenChangeRequestHandler) WithMissions(p MissionPublisher) *OpenChangeRequestHandler {
	h.mission = p
	return h
}

// NewOpenChangeRequestHandler wires the handler. Nil-safe: a missing required
// dependency (resolver/source/disclosure) surfaces a clear error at Execute
// rather than panicking. store is optional (the push-rejected fallback still
// parks without it, minus the downloadable patch). taint is optional (nil
// disables the untrusted-content review gate).
//
// disclosure is REQUIRED, on the same terms as PostReviewHandler's. A pull
// request reaches a human — the developer who reviews and un-drafts it, and on a
// public repository anyone reading the PR list — and this surface does not go
// through the dispatcher chokepoint that covers channels (G6 finding C,
// 2026-07-30). The draft gate is the Art 50(4) control and it is not a
// substitute: "review before merge" says nothing about who wrote the text. A nil
// disclosure makes Execute refuse rather than publish undisclosed.
func NewOpenChangeRequestHandler(resolver ProviderResolver, source PublishSource, store ArtifactStore, taint TaintGate, disclosure Discloser) *OpenChangeRequestHandler {
	return &OpenChangeRequestHandler{resolver: resolver, source: source, store: store, taint: taint, disclosure: disclosure}
}

// Name implements executor.SystemHandler.
func (h *OpenChangeRequestHandler) Name() string { return "forge.open_change_request" }

// openResult is the handler's result envelope (also the resume short-circuit:
// on re-run the same CR URL comes back, so downstream steps are stable).
type openResult struct {
	CRURL  string `json:"cr_url"`
	Branch string `json:"branch"`
	State  string `json:"state"` // "opened" (OpenChangeRequest is idempotent, returning the existing URL when present), "updated" for a mission's round, or "no_change"
	// Diagnostics (2026-06-13): surfaced in the result envelope (logged by the
	// executor's system-step success path) so a no_change skip is debuggable —
	// it shows which base/sha were compared and the commit count that drove the
	// decision, without threading a logger through the handler.
	Base    string `json:"base,omitempty"`
	SHA     string `json:"sha,omitempty"`
	GitDir  string `json:"git_dir,omitempty"`
	Commits int    `json:"commits_beyond_base,omitempty"`
	CountOK bool   `json:"count_ok,omitempty"`
}

// Execute implements executor.SystemHandler.
func (h *OpenChangeRequestHandler) Execute(ctx context.Context, in executor.SystemStepInput) (executor.SystemStepResult, error) {
	const name = "forge.open_change_request"
	if h == nil || h.resolver == nil || h.source == nil {
		return executor.SystemStepResult{}, errors.New(name + ": handler is missing required dependencies (resolver/source)")
	}
	// Fail closed, and fail EARLY: unable to disclose means unable to publish.
	// Checked here with the other dependencies rather than beside the
	// OpenChangeRequest call that consumes the notice, so a misconfigured daemon
	// never pushes a branch it then cannot open a pull request for — that would
	// leave a branch on a public forge with nothing explaining it.
	if h.disclosure == nil {
		return executor.SystemStepResult{}, errors.New(name +
			": handler is missing required dependencies (disclosure) — refusing to open " +
			"an undisclosed AI-authored pull request (EU AI Act Art 50(1))")
	}
	missionJob, err := executor.MissionJob(in.Task)
	if err != nil {
		return executor.SystemStepResult{}, &forgeapi.PermanentError{Op: name, Detail: err.Error()}
	}
	if missionJob != nil && (h.mission == nil || h.taint == nil) {
		return executor.SystemStepResult{}, errors.New(name + ": this daemon cannot publish for a mission: the source or the untrusted-content gate is missing")
	}
	job, err := forgeJobFromTask(in.Task, name)
	if err != nil {
		return executor.SystemStepResult{}, err
	}
	provider, err := h.resolver.ForgeProvider(ctx, in.Task.ProjectID)
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("%s: resolve provider: %w", name, err)
	}
	base := job.DefaultBranch
	if base == "" {
		base = "main"
	}
	// since is where the change starts that this step publishes.
	since, branch := base, branchForJob(*job)
	title, body, commitMessage := h.draftText(ctx, in, *job)
	var gitDir, sha string
	if missionJob != nil {
		branch = missionBranch(*job, in.Task.ID)
		if job.IsRound() {
			since = job.HeadSHA
		}
		body += h.modelsLine(ctx, in)
		var origin string
		if gitDir, sha, origin, err = h.mission.MissionWork(ctx, in.Task, commitMessage); err != nil {
			return executor.SystemStepResult{}, fmt.Errorf("%s: read the task's work: %w", name, err)
		}
		host := ""
		if b, ok := provider.(forgeapi.BranchReader); ok {
			host = b.RepoHost()
		}
		if h.mission.ChangeRequestRepo(in.Task.ProjectID, host, origin) != job.Repo {
			return parked(executor.PublishBlockedSignal{
				Reason:      fmt.Sprintf("No change request was opened in %s: the project no longer allows it, or its clone now pushes elsewhere (%s).", job.Repo, origin),
				Remediation: "check forge.issues.open_change_requests, forge.issues.repos and the origin of the project's clone, then answer to publish the same work again",
				StepOnly:    true,
			}), nil
		}
		if job.IsRound() {
			body += fmt.Sprintf("\n\nCommits: %.12s to %.12s", job.HeadSHA, sha)
		}
	} else if gitDir, sha, err = h.source.PublishSource(ctx, in.Task); err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("%s: locate publish source: %w", name, err)
	}

	// Nothing to publish: if the head has no commits beyond the base, the child
	// produced no merged change (e.g. it checkpointed/failed). Opening a change
	// request with no diff would error; instead skip cleanly so the task
	// COMPLETEs as a no-op rather than FAILing (incident 2026-06-13).
	n, countOK := commitsBeyondBase(ctx, gitDir, since, sha)
	if countOK && n == 0 {
		out, _ := json.Marshal(openResult{
			Branch: branch, State: "no_change",
			Base: base, SHA: sha, GitDir: gitDir, Commits: n, CountOK: countOK,
		})
		return executor.SystemStepResult{Result: out}, nil
	}
	if missionJob != nil {
		if !countOK {
			return executor.SystemStepResult{}, fmt.Errorf("%s: the commits beyond %s could not be counted", name, since)
		}
		from := "origin/" + base
		if job.IsRound() {
			from = since
		}
		guarded, err := automationPaths(ctx, provider, job.Repo)
		if err != nil {
			return parked(executor.PublishBlockedSignal{
				Reason:      "Nothing was published: which files decide what the repository's automation runs could not be read: " + err.Error(),
				Remediation: "answer to let the task try again",
				StepOnly:    true,
			}), nil
		}
		paths, err := workflowPaths(ctx, gitDir, from, sha, guarded)
		if err != nil {
			return executor.SystemStepResult{}, fmt.Errorf("%s: list the changed files: %w", name, err)
		}
		if len(paths) > 0 {
			return h.parkWithPatch(ctx, in, since, sha, gitDir, branch, executor.PublishBlockedSignal{
				Reason:      "Nothing was published: the change touches " + strings.Join(paths, ", ") + ", which can decide what the repository's automation runs.",
				Remediation: "read the attached patch and submit it yourself if it is right, or tell the task to leave these files alone",
			}), nil
		}
	}

	// Untrusted-content review gate (taint-lineage-tracking §4.5): under a
	// project's enforce mode, an autonomous forge write derived from untrusted
	// lineage PARKS for operator review BEFORE the push happens. Checked here
	// (past the no_change short-circuit, so we never park a write that would
	// open nothing) and before PushBranch, so the operator reviews before any
	// remote side effect. off/advisory return (nil,nil) and proceed.
	if h.taint != nil {
		w := executor.ForgeWrite{ProjectID: in.Task.ProjectID, TaskID: in.Task.ID, Describe: func() (string, bool) {
			return describeChangeRequest(ctx, *job, title, body, gitDir, base, since, sha, branch)
		}}
		if in.Execution != nil {
			w.ExecutionID = in.Execution.ID
		}
		sig, terr := h.taint.ReviewForgeWrite(ctx, w)
		var denied *executor.WriteDeniedError
		switch {
		case errors.As(terr, &denied):
			return executor.SystemStepResult{}, fmt.Errorf("%s: %w", name, denied)
		case terr != nil:
			// Fail CLOSED (M5): a reviewer error must never let an autonomous
			// write through. ReviewForgeWrite folds resolution errors into a
			// mode-aware decision internally (enforce → park, off/advisory →
			// proceed) and does not surface them here, so a non-nil error is an
			// unexpected contract break — take the conservative path and park for
			// operator review rather than pushing unreviewed.
			park := sig
			if park == nil {
				park = &executor.TaintReviewSignal{State: executor.TaintReviewState, SourceCount: 0, ShownCount: 0}
			}
			park.DraftTitle, park.DraftText = title, body
			out, _ := json.Marshal(park)
			return executor.SystemStepResult{Result: out}, nil
		case sig != nil:
			sig.DraftTitle, sig.DraftText = title, body
			out, _ := json.Marshal(sig)
			return executor.SystemStepResult{Result: out}, nil
		}
	}

	if job.IsRound() {
		return h.addToDraft(ctx, in, *job, provider, gitDir, sha, body, n)
	}

	if err := provider.PushBranch(ctx, gitDir, job.Repo, branch, sha); err != nil {
		// A remote REJECTION (missing permission, protected branch, …) is not
		// retry-fixable as-is. Rather than fail (→ retry loop / silent skip),
		// capture the committed change as a mail-in patch and signal the
		// executor to PARK the task awaiting operator action.
		if pre, ok := forgeapi.AsPushRejected(err); ok {
			return h.blockedResult(ctx, in, base, sha, gitDir, branch, pre), nil
		}
		return executor.SystemStepResult{}, fmt.Errorf("%s: push branch %s: %w", name, branch, err)
	}

	// Always open as a DRAFT: these are LLM-authored changes, so a human must
	// review and mark ready (or discard) before merge — never an auto-mergeable
	// PR. (isFeature now only affects the branch name + title verb.)
	url, err := provider.OpenChangeRequest(ctx, forgeapi.ChangeRequestSpec{
		Repo:  job.Repo,
		Head:  branch,
		Base:  base,
		Title: title,
		// Same notice, same separator as forge.post_review: both sinks in this
		// abstraction disclose identically, so the perimeter is one rule rather
		// than a per-sink convention an auditor has to be walked through.
		Body:   aidisclosure.WithFooter(body, h.disclosure.PublicationNotice()),
		Labels: job.Labels,
		Draft:  true,
	})
	if err != nil && missionJob != nil {
		// The branch is there: failing would spend the task's work again.
		return parked(executor.PublishBlockedSignal{
			Reason:      fmt.Sprintf("The change is on branch %q of %s, but the change request could not be opened: %v", branch, job.Repo, err),
			Remediation: "open the change request yourself, or answer to let the task try again",
			StepOnly:    true,
		}), nil
	}
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("%s: open change request: %w", name, err)
	}

	out, err := json.Marshal(openResult{
		CRURL: url, Branch: branch, State: "opened",
		Base: base, SHA: sha, GitDir: gitDir, Commits: n, CountOK: countOK,
	})
	if err != nil {
		return executor.SystemStepResult{}, fmt.Errorf("%s: marshal result: %w", name, err)
	}
	return executor.SystemStepResult{Result: out}, nil
}

// blockedResult builds the awaiting-operator PARK signal for an un-pushable
// change: a one-line reason + a kind-specific remediation, plus (best-effort) a
// git-am-able patch of the committed change attached as a downloadable OUTPUT
// artifact so the operator can submit it by hand. The executor turns this signal
// into an AWAITING_INPUT hand-off (no failure, no retry). Never errors — a park
// with a reason is always better than failing.
func (h *OpenChangeRequestHandler) blockedResult(ctx context.Context, in executor.SystemStepInput, base, sha, gitDir, branch string, pre *forgeapi.PushRejectedError) executor.SystemStepResult {
	return h.parkWithPatch(ctx, in, base, sha, gitDir, branch, executor.PublishBlockedSignal{
		Reason:      fmt.Sprintf("Could not open a change request: branch %q was rejected by the forge (%s). %s", branch, pre.Kind, pre.Output),
		Remediation: pre.Kind.Remediation(),
		StepOnly:    true,
	})
}

// parkWithPatch parks the task with the change attached, when it can be stored.
func (h *OpenChangeRequestHandler) parkWithPatch(ctx context.Context, in executor.SystemStepInput, base, sha, gitDir, branch string, sig executor.PublishBlockedSignal) executor.SystemStepResult {
	if h.store != nil && in.Task != nil && in.Execution != nil {
		if patch, err := patchFromBase(ctx, gitDir, base, sha); err == nil && len(patch) > 0 {
			artName := "unpushable-" + strings.ReplaceAll(branch, "/", "-") + ".patch"
			if art := h.storePatch(ctx, in, artName, patch); art != nil {
				sig.ArtifactID = art.ID
				sig.ArtifactName = art.Name
			}
		}
	}
	return parked(sig)
}

func parked(sig executor.PublishBlockedSignal) executor.SystemStepResult {
	sig.State = executor.SystemStepBlockedState
	out, _ := json.Marshal(sig)
	return executor.SystemStepResult{Result: out}
}

// storePatch writes the patch bytes to a temp file and persists it as a task
// OUTPUT artifact (the store reads from a path). Returns nil on any failure —
// the caller degrades to a park without the downloadable patch.
func (h *OpenChangeRequestHandler) storePatch(ctx context.Context, in executor.SystemStepInput, name string, patch []byte) *persistence.Artifact {
	f, err := os.CreateTemp("", "vornik-patch-*.patch")
	if err != nil {
		return nil
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, werr := f.Write(patch); werr != nil {
		_ = f.Close()
		return nil
	}
	if cerr := f.Close(); cerr != nil {
		return nil
	}
	art, err := h.store.Store(ctx, in.Task.ProjectID, in.Execution.ID, in.Task.ID, name, tmp)
	if err != nil {
		return nil
	}
	return art
}
