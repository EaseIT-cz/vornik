// Package gitlab is the GitLab ForgeProvider: REST API v4 for gitlab.com and
// self-managed instances (GitHub #1133, forge-provider-design.md §10).
package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/forgereview"
	"vornik.io/vornik/internal/integrations/dialguard"
	"vornik.io/vornik/internal/secretstore"
)

const (
	httpTimeout      = 30 * time.Second
	maxResponseBytes = 1 << 20 // 1 MiB, as GitHub's: diffs can be large
	errBodyExcerpt   = 300
	who              = "forge/gitlab"
)

func init() {
	forge.Describe(forge.ProviderGitLab, (*Provider)(nil))
	forge.Register(forge.ProviderGitLab, func(cfg forge.Config) (forge.ForgeProvider, error) {
		return New(cfg)
	})
}

// Provider talks to one GitLab instance with one access token.
type Provider struct {
	// AIMarking marks posted bodies (EU AI Act Art 50(2)), as GitHub's do.
	forge.AIMarking

	baseURL  string // the instance, no trailing slash
	apiBase  string // baseURL + /api/v4
	tokenEnv string
	mention  string
	// labelsOnOpen: forge.GitLabConfig.LabelsOnOpen.
	labelsOnOpen bool

	httpClient *http.Client
	// token reads the access token at each call, so a rotated token
	// applies without a restart. Tests replace it.
	token func() string
	// self caches the token's user id (author.go).
	selfMu sync.Mutex
	self   int64
	// issueMu keeps one close at a time, so its comment is posted once, and one
	// label write that has to read the issue first.
	issueMu sync.Mutex

	// push publishes a branch; tests replace it.
	push func(ctx context.Context, gitDir, branch, sha, token string) error
}

// New builds a GitLab provider from cfg.GitLab.
func New(cfg forge.Config) (*Provider, error) {
	g := cfg.GitLab
	base := strings.TrimRight(strings.TrimSpace(g.BaseURL), "/")
	if base == "" {
		base = "https://gitlab.com"
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("%s: base_url %q is not an http(s) URL", who, base)
	}
	tokenEnv := strings.TrimSpace(g.TokenEnv)
	if tokenEnv == "" {
		tokenEnv = "GITLAB_TOKEN"
	}
	client, err := guardedClient(u.Hostname(), g.AllowedCIDRs)
	if err != nil {
		return nil, err
	}
	return &Provider{
		baseURL:  base,
		apiBase:  base + "/api/v4",
		tokenEnv: tokenEnv,
		mention:  strings.TrimSpace(cfg.MentionHandle),

		labelsOnOpen: g.LabelsOnOpen,

		httpClient: client,
		token:      func() string { return secretstore.Value(tokenEnv) },
		push:       gitPush,
	}, nil
}

// ClientForTest replaces the guarded client, which refuses loopback, so that a
// test of another package can use a fake server.
func ClientForTest(p *Provider, c *http.Client) { p.httpClient = c }

// guardedClient dials through dialguard (AGENTS.md §8): public addresses
// only, unless allowedCIDRs is set, which lets the instance's own host name
// reach private addresses inside those ranges and nowhere else (never
// loopback, link-local or a metadata address). Redirects are refused, as
// PRIVATE-TOKEN is a custom header Go would carry to another host.
func guardedClient(host string, allowedCIDRs []string) (*http.Client, error) {
	g := dialguard.DialGuard{}
	if len(allowedCIDRs) > 0 {
		// The same private-ranges-only rule as project validation, kept
		// here too so the boundary does not depend on the caller.
		pins, err := companionpush.ParseAllowedCIDRs(allowedCIDRs)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", who, err)
		}
		g.PrivateHosts = []string{host}
		g.PrivatePins = pins
	}
	return g.NoRedirectHTTPClient(httpTimeout), nil
}

// Name is the provider discriminator.
func (p *Provider) Name() string { return forge.ProviderGitLab }

func (p *Provider) mentionHandle() string {
	if p == nil || p.mention == "" {
		return forgereview.DefaultHandle
	}
	return p.mention
}

// hookPayload is the part of a merge_request, note or issue hook the
// classifier reads (field shapes recorded from GitLab CE 19.7.0).
type hookPayload struct {
	ObjectKind string `json:"object_kind"`
	User       struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	} `json:"user"`
	Project struct {
		PathWithNamespace string `json:"path_with_namespace"`
		DefaultBranch     string `json:"default_branch"`
	} `json:"project"`
	ObjectAttributes struct {
		ID  int64  `json:"id"`
		SHA string `json:"sha"`
		// Source is a string on a pipeline hook (merge_request_event, push,
		// api) but an object (the source project) on a merge request hook,
		// so it is read only where it is a string (pipelineSource).
		Source       json.RawMessage `json:"source"`
		Status       string          `json:"status"`
		IID          int             `json:"iid"`
		Action       string          `json:"action"`
		State        string          `json:"state"`
		Title        string          `json:"title"`
		Description  string          `json:"description"`
		Draft        bool            `json:"draft"`
		Oldrev       string          `json:"oldrev"`
		LastCommit   commit          `json:"last_commit"`
		Note         string          `json:"note"`
		NoteableType string          `json:"noteable_type"` //nolint:misspell // GitLab's own field name
		DiscussionID string          `json:"discussion_id"`
	} `json:"object_attributes"`
	Labels  []label `json:"labels"`
	Changes struct {
		Draft *struct {
			Previous bool `json:"previous"`
			Current  bool `json:"current"`
		} `json:"draft"`
		Labels *struct {
			Previous []label `json:"previous"`
			Current  []label `json:"current"`
		} `json:"labels"`
	} `json:"changes"`
	Issue *struct {
		IID   int    `json:"iid"`
		Title string `json:"title"`
	} `json:"issue"`
	MergeRequest *struct {
		IID         int    `json:"iid"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Draft       bool   `json:"draft"`
		State       string `json:"state"`
		LastCommit  commit `json:"last_commit"`
	} `json:"merge_request"`
}

type commit struct {
	ID string `json:"id"`
}

type label struct {
	Title string `json:"title"`
}

func labelTitles(ls []label) []string {
	if len(ls) == 0 {
		return nil
	}
	out := make([]string, 0, len(ls))
	for _, l := range ls {
		out = append(out, l.Title)
	}
	return out
}

// headRef is the ref GitLab keeps for a merge request's head; it resolves
// on the target project even for a fork.
func headRef(iid int) string { return fmt.Sprintf("refs/merge-requests/%d/head", iid) }

// ClassifyEvent turns a verified GitLab hook into a ForgeJob. The event kind
// comes from object_kind, as the relay passes no headers. GitLab's actions
// are normalized to the neutral names (§10.1.1). Pipelines are #1135's.
func (p *Provider) ClassifyEvent(_ http.Header, body []byte) (forge.ForgeJob, bool) {
	var pl hookPayload
	if err := json.Unmarshal(body, &pl); err != nil || pl.Project.PathWithNamespace == "" {
		return forge.ForgeJob{}, false
	}
	job := forge.ForgeJob{
		Provider:      forge.ProviderGitLab,
		Repo:          pl.Project.PathWithNamespace,
		DefaultBranch: pl.Project.DefaultBranch,
	}
	oa := pl.ObjectAttributes
	switch pl.ObjectKind {
	case "merge_request":
		action := mergeRequestAction(pl)
		if action == "" || oa.IID == 0 {
			return forge.ForgeJob{}, false
		}
		job.Action = action
		job.Number = oa.IID
		job.IsChangeRequest = true
		job.IsDraft = oa.Draft
		job.HeadSHA = oa.LastCommit.ID
		job.HeadRef = headRef(oa.IID)
		job.Labels = labelTitles(pl.Labels)
		job.Title = oa.Title
		job.Body = oa.Description
		return job, true
	case "issue":
		// Like GitHub, only a label is the maintainer's "handle this".
		labelled := oa.Action == "update" && gainsLabel(pl)
		if p.labelsOnOpen && oa.Action == "open" {
			labelled = len(pl.Labels) > 0
			// Only a Reporter labels an existing issue, but a guest can set labels
			// while creating one, so the label alone proves nothing here.
			job.NeedsTrustedAuthor, job.AuthorID = true, pl.User.ID
		}
		if oa.IID == 0 || !labelled {
			return forge.ForgeJob{}, false
		}
		job.Action = "labeled"
		job.Number = oa.IID
		job.Labels = labelTitles(pl.Labels)
		job.Title = oa.Title
		job.Body = oa.Description
		return job, true
	case "note":
		return p.classifyNote(pl, job)
	case "pipeline":
		return classifyPipeline(pl, job)
	default:
		return forge.ForgeJob{}, false
	}
}

// mergeRequestAction maps a merge_request hook to a neutral action, or ""
// for one that asks for nothing (§10.1.1).
func mergeRequestAction(pl hookPayload) string {
	oa := pl.ObjectAttributes
	switch oa.Action {
	case "open":
		return "opened"
	case "reopen":
		return "reopened"
	case "update":
		if oa.State != "" && oa.State != "opened" {
			return ""
		}
		if oa.Oldrev != "" && oa.Oldrev != oa.LastCommit.ID {
			return "synchronize"
		}
		if d := pl.Changes.Draft; d != nil && d.Previous && !d.Current {
			return "ready_for_review"
		}
	}
	return ""
}

// gainsLabel reports whether an issue update added a label.
func gainsLabel(pl hookPayload) bool {
	c := pl.Changes.Labels
	if c == nil {
		return false
	}
	had := map[string]bool{}
	for _, l := range c.Previous {
		had[l.Title] = true
	}
	for _, l := range c.Current {
		if !had[l.Title] {
			return true
		}
	}
	return false
}

// classifyNote turns a note into an on-demand job: a command on a merge
// request (review, full review, pause, resume), or a mention that names no
// command on a merge request or an issue, which asks for an answer
// (GitHub #1134, §10.3a). A note hook carries the merge request's head, so a
// GitLab command can be incremental.
//
// AuthorIsTrusted stays false here: the hook carries no access level. The
// relay asks GitLab through CheckAuthor (author.go) using AuthorID, and
// fails closed when it cannot.
func (p *Provider) classifyNote(pl hookPayload, job forge.ForgeJob) (forge.ForgeJob, bool) {
	oa := pl.ObjectAttributes
	mr := pl.MergeRequest
	onMR := oa.NoteableType == "MergeRequest" && mr != nil && mr.IID != 0
	onIssue := oa.NoteableType == "Issue" && pl.Issue != nil && pl.Issue.IID != 0
	if !onMR && !onIssue {
		return forge.ForgeJob{}, false
	}
	job.OnDemand = true
	job.CommentBody = oa.Note
	job.CommentAuthor = pl.User.Username
	job.AuthorID = pl.User.ID
	job.AuthorIsBot = isProjectBotName(pl.User.Username)
	job.ThreadID = oa.DiscussionID
	if onMR {
		job.Number = mr.IID
		job.Title = mr.Title
		job.IsChangeRequest = true
		job.HeadSHA = mr.LastCommit.ID
		job.HeadRef = headRef(mr.IID)
		if cmd := forgereview.ParseCommandFor(p.mentionHandle(), oa.Note); cmd != forgereview.CmdNone {
			job.Action = "comment_command"
			job.Command = cmd.String()
			job.FullReview = cmd == forgereview.CmdFullReview
			job.ThreadID = ""
			return job, true
		}
	} else {
		job.Number = pl.Issue.IID
		job.Title = pl.Issue.Title
	}
	if !forgereview.MentionsHandle(oa.Note, p.mentionHandle()) {
		return forge.ForgeJob{}, false
	}
	job.Action = forge.ActionMention
	job.Command = forge.CommandReply
	return job, true
}

// pipelineConclusions maps GitLab's terminal pipeline statuses to the
// neutral CI conclusions. Every other status (pending, running, canceling,
// and a late running after a terminal one) is ignored (§10.4a).
var pipelineConclusions = map[string]string{
	"success":  "success",
	"failed":   "failure",
	"canceled": "cancelled",
}

// classifyPipeline turns a finished pipeline into a ci_run.completed job
// (GitHub #1135, forge-provider-design.md §10.4a). The pipeline's name and
// variables are not read: GitLab expands variables in the name, and a
// trigger can pass secrets in either. Only a pipeline run for a merge
// request carries it; for a branch pipeline Number stays 0 and FetchCIRun
// finds the merge request.
func classifyPipeline(pl hookPayload, job forge.ForgeJob) (forge.ForgeJob, bool) {
	oa := pl.ObjectAttributes
	conclusion, terminal := pipelineConclusions[oa.Status]
	if !terminal || oa.ID == 0 || oa.SHA == "" {
		return forge.ForgeJob{}, false
	}
	job.Action = "completed"
	job.HeadSHA = oa.SHA
	if mr := pl.MergeRequest; mr != nil && mr.IID != 0 {
		job.Number = mr.IID
		job.HeadRef = headRef(mr.IID)
	}
	job.CI = &forge.CIRef{
		RunID:        oa.ID,
		HeadSHA:      oa.SHA,
		Conclusion:   conclusion,
		WorkflowName: ciConfigPath + " (" + pipelineSource(oa.Source) + ")",
		WorkflowPath: ciConfigPath,
	}
	return job, true
}

// pipelineSource is a pipeline hook's source ("push", "api",
// "merge_request_event"), or "pipeline" when it is not a string.
func pipelineSource(raw json.RawMessage) string {
	var src string
	if json.Unmarshal(raw, &src) != nil || src == "" {
		return "pipeline"
	}
	return src
}

// ciConfigPath is the pipeline definition GitLab reads by default.
const ciConfigPath = ".gitlab-ci.yml"

// isProjectBotName reports the username GitLab gives a project or group
// access token's bot user: project_<id>_bot… or group_<id>_bot…
// (recorded: project_1_bot_2d2cb19e7343449fe22515075bb8a066).
func isProjectBotName(name string) bool {
	for _, kind := range []string{"project_", "group_"} {
		rest, ok := strings.CutPrefix(name, kind)
		if !ok {
			continue
		}
		id, tail, ok := strings.Cut(rest, "_")
		if ok && id != "" && strings.Trim(id, "0123456789") == "" && strings.HasPrefix(tail, "bot") {
			return true
		}
	}
	return false
}
