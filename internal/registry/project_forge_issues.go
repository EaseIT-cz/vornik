package registry

import (
	"fmt"
	"strings"
	"vornik.io/vornik/internal/forge"
)

// ProjectForgeIssues grants task agents bounded issue access. All writes default off.
type ProjectForgeIssues struct {
	Repos         []string `yaml:"repos" since:"2026.10.6" doc:"Repositories (owner/repo, or a GitLab project with all its groups, such as group/subgroup/project) task agents may read and write issues in, together with the project's other configured repositories. Never inferred from task input."`
	LabelsEnabled bool     `yaml:"labels_enabled" since:"2026.10.6" doc:"Lets task agents add labels from allowed_labels. Off by default."`
	AllowedLabels []string `yaml:"allowed_labels" since:"2026.10.6" doc:"The only labels task agents may add; every requested label must be on the list."`
	CloseEnabled  bool     `yaml:"close_enabled" since:"2026.10.6" doc:"Lets task agents close an issue as a duplicate of another, with an explanation."`
	// WritesWithoutApproval is the operator's explicit acceptance that a
	// task agent, steered by untrusted issue text, may label and close
	// issues with no human approval. Every write is refused without it
	// (audit 2026-10-12; phone approval is design open question Q-FI1).
	// see LLD § https://docs.vornik.io "Issue triage writes: prompt injection and approval (2026-10-12)"
	WritesWithoutApproval bool `yaml:"writes_without_approval" since:"2026.10.6" doc:"Explicitly accepts that a task agent steered by untrusted issue text may label and close issues with no human approval. Every such write is refused without it."`

	// The weekly grooming keys (GitHub #965; github-app-channel design,
	// "Phase 2b: unattended weekly grooming"). All opt-in; Validate fails
	// closed on each.
	//
	// RemovableLabels are the only labels forge_move_label may take off; a
	// subset of AllowedLabels. EvidenceLabels must carry a default-branch
	// commit that cites the issue whenever they are added; a subset of
	// AllowedLabels.
	RemovableLabels []string `yaml:"removable_labels" since:"2026.12.1" doc:"The only labels forge_move_label may remove; must be a subset of allowed_labels."`
	EvidenceLabels  []string `yaml:"evidence_labels" since:"2026.12.1" doc:"Labels that may be added only with a default-branch commit citing the issue; must be a subset of allowed_labels."`
	// CommentsEnabled lets a role post marked status comments
	// (forge_add_comment), at most MaxCommentsPerRun a run.
	CommentsEnabled   bool `yaml:"comments_enabled" since:"2026.12.1" doc:"Lets a role post marked status comments, at most max_comments_per_run per run."`
	MaxCommentsPerRun int  `yaml:"max_comments_per_run" since:"2026.12.1" doc:"Most status comments a role posts in one run, 1 to 500; required when comments_enabled is on."`
	// MaxLabelWritesPerRun caps label adds and moves a run. 0 is no cap,
	// as before this key; it must be set once RemovableLabels is.
	MaxLabelWritesPerRun int `yaml:"max_label_writes_per_run" since:"2026.12.1" doc:"Caps label additions and moves in one run. Zero means no cap, as before this key existed; it must be set once removable_labels is configured."`
	// CloseBatchesEnabled lets the grooming run propose closes as /inbox
	// approval rows (forge.close_issue), at most MaxCloseProposalsPerRun a
	// run; each closes only when approved. Separate from CloseEnabled, the
	// agents' duplicate-only close.
	CloseBatchesEnabled     bool `yaml:"close_batches_enabled" since:"2026.12.1" doc:"Lets the grooming run propose issue closes as approval rows, at most max_close_proposals_per_run per run; each issue closes only when approved. This is separate from close_enabled, which controls the agents' duplicate-only close."`
	MaxCloseProposalsPerRun int  `yaml:"max_close_proposals_per_run" since:"2026.12.1" doc:"Most close proposals a grooming run submits, 1 to 500; required when close_batches_enabled is on."`
	// CustomerLinesEnabled lets the grooming run write the customer line on
	// an open issue that has none (forge_set_customer_line, GitHub #1180), at
	// most MaxCustomerLinesPerRun a run. It adds a line, never replaces one.
	CustomerLinesEnabled   bool `yaml:"customer_lines_enabled" since:"2026.12.6" doc:"Lets the grooming run add a plain-words 'For the customer' line at the top of an open issue that has none, at most max_customer_lines_per_run per run. It never replaces a line a person wrote."`
	MaxCustomerLinesPerRun int  `yaml:"max_customer_lines_per_run" since:"2026.12.6" doc:"Most customer lines the grooming run adds in one run, 1 to 500; required when customer_lines_enabled is on."`
	// OpenChangeRequests lets a mission's task publish its change for an issue
	// (GitHub #1260; missions design 10.15).
	OpenChangeRequests bool `yaml:"open_change_requests" since:"2027.1.0" doc:"Lets a mission start a task for an open, unassigned issue and lets that task open a draft pull request (on GitLab a draft merge request), when its workflow has the step forge.open_change_request. The repository is the origin of the project's clone and must be in repos. The GitHub App then needs write access to contents and pull requests there; a GitLab access token needs the Developer role and the scopes api and write_repository. The mission may also add commits and one comment to such a draft of its own, for its review comments and failed checks (on GitLab failed jobs); the App then needs read access to checks and Actions. Nothing marks the draft ready or merges it."`
	// MaxReadsPerRun raises one task's forge read budget above the default
	// 100 calls (GitHub #1050): a grooming run reads up to 10 listing pages
	// and 8 issues a page. 0 keeps 100; the byte ceiling is unchanged.
	MaxReadsPerRun int `yaml:"max_reads_per_run" since:"2026.12.3" doc:"Raises one task's forge read budget above the default 100 calls. Zero keeps the default of 100; the byte ceiling is unchanged."`
	// DryRun makes every write tool report what it would do and write
	// nothing, and submits no close row.
	DryRun bool `yaml:"dry_run" since:"2026.12.1" doc:"Makes every issue-write tool report what it would do without writing anything, and submits no close proposal."`
}

// MaxGroomingCap bounds each per-run cap, so a typo cannot lift one.
const MaxGroomingCap = 500

// WritesEffective reports whether any unapproved issue write can actually
// happen: an opt-in AND the operator's acceptance of unapproved writes.
// Close batches are not one: each close is approved on the phone (#965).
func (p ProjectForgeIssues) WritesEffective() bool {
	return p.WritesWithoutApproval && (p.LabelsEnabled || p.CloseEnabled || p.CommentsEnabled || p.CustomerLinesEnabled)
}

// Validate checks the label scopes and caps; Project.Validate checks Repos,
// whose form depends on the forge.
func (p ProjectForgeIssues) Validate() error {
	if err := forge.ValidateIssueLabels(p.AllowedLabels); err != nil {
		return err
	}
	return p.validateGrooming()
}

// validateGrooming checks the #965 keys, failing closed.
func (p ProjectForgeIssues) validateGrooming() error {
	for _, l := range [...]struct {
		key    string
		labels []string
	}{{"removable_labels", p.RemovableLabels}, {"evidence_labels", p.EvidenceLabels}} {
		for _, name := range l.labels {
			if !containsLabel(p.AllowedLabels, name) {
				return fmt.Errorf("forge.issues.%s: %q is not in allowed_labels", l.key, name)
			}
		}
	}
	for _, c := range [...]struct {
		key string
		n   int
	}{{"max_comments_per_run", p.MaxCommentsPerRun}, {"max_label_writes_per_run", p.MaxLabelWritesPerRun}, {"max_close_proposals_per_run", p.MaxCloseProposalsPerRun}, {"max_reads_per_run", p.MaxReadsPerRun}, {"max_customer_lines_per_run", p.MaxCustomerLinesPerRun}} {
		if c.n < 0 || c.n > MaxGroomingCap {
			return fmt.Errorf("forge.issues.%s: %d is outside 0..%d", c.key, c.n, MaxGroomingCap)
		}
	}
	switch {
	case p.OpenChangeRequests && len(p.Repos) == 0:
		return fmt.Errorf("forge.issues.open_change_requests: name the repository in repos")
	case p.CommentsEnabled && p.MaxCommentsPerRun == 0:
		return fmt.Errorf("forge.issues.max_comments_per_run: set a cap above 0 when comments_enabled is on")
	case len(p.RemovableLabels) > 0 && p.MaxLabelWritesPerRun == 0:
		return fmt.Errorf("forge.issues.max_label_writes_per_run: set a cap above 0 when removable_labels is set")
	case p.CloseBatchesEnabled && p.MaxCloseProposalsPerRun == 0:
		return fmt.Errorf("forge.issues.max_close_proposals_per_run: set a cap above 0 when close_batches_enabled is on")
	case p.CustomerLinesEnabled && p.MaxCustomerLinesPerRun == 0:
		return fmt.Errorf("forge.issues.max_customer_lines_per_run: set a cap above 0 when customer_lines_enabled is on")
	}
	return nil
}

// LabelRemovable reports whether forge_move_label may take name off.
func (p ProjectForgeIssues) LabelRemovable(name string) bool {
	return containsLabel(p.RemovableLabels, name)
}

// NeedsEvidence reports whether adding name needs a citing commit.
func (p ProjectForgeIssues) NeedsEvidence(name string) bool {
	return containsLabel(p.EvidenceLabels, name)
}

func containsLabel(set []string, name string) bool {
	for _, l := range set {
		if l == name {
			return true
		}
	}
	return false
}

// validateForgeRepo accepts owner/repo, and on GitLab a project in nested
// groups too (GitHub #1137).
func (p *Project) validateForgeRepo(repo string) error {
	if strings.TrimSpace(p.Forge.Provider) == forge.ProviderGitLab {
		return forge.ValidateRepoPath(repo)
	}
	return forge.ValidateIssueRepo(repo)
}

// ChangeRequestRepo is the listed repository that a clone with this origin
// (host/owner/repository, or host/group/subgroup/project) pushes to, or "" when a mission may open no change
// request there. The push carries the forge's token, so its host must be the
// forge's own. host has a path when the forge runs under one.
func (p *Project) ChangeRequestRepo(host, origin string) string {
	if p == nil || !p.Forge.Issues.OpenChangeRequests {
		return ""
	}
	at := len(host)
	if host == "" || len(origin) <= at+1 || !strings.EqualFold(origin[:at+1], host+"/") {
		return ""
	}
	repo := origin[at+1:]
	for _, listed := range p.Forge.Issues.Repos {
		if strings.EqualFold(listed, repo) {
			return listed
		}
	}
	return ""
}

// ForgeIssueRepoAllowed never infers scope from task input or clone remotes.
func (p *Project) ForgeIssueRepoAllowed(repo string) bool {
	if p == nil || p.validateForgeRepo(repo) != nil {
		return false
	}
	// One set for "the repositories this project is scoped to", shared with
	// the webhook repository scope (GitHub #407).
	for _, allowed := range p.ForgeRepos() {
		if strings.EqualFold(allowed, repo) {
			return true
		}
	}
	return false
}

// LabelsAllowed requires opt-in and exact membership for every requested label.
func (p ProjectForgeIssues) LabelsAllowed(labels []string) bool {
	if !p.LabelsEnabled || forge.ValidateIssueLabels(labels) != nil {
		return false
	}
	for _, l := range labels {
		found := false
		for _, a := range p.AllowedLabels {
			if l == a {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// IssueLabelName is the project's own name for a label a tool call asks for. The
// grooming workflow says release:next; a GitLab project can list the scoped
// release::next instead (GitHub #1137). A listed name always means itself.
func (p *Project) IssueLabelName(name string) string {
	if p == nil || strings.TrimSpace(p.Forge.Provider) != forge.ProviderGitLab || containsLabel(p.Forge.Issues.AllowedLabels, name) {
		return name
	}
	if scoped := strings.Replace(name, ":", "::", 1); containsLabel(p.Forge.Issues.AllowedLabels, scoped) {
		return scoped
	}
	return name
}

// ManagedLabels preserves labels beyond the grant while replacing managed labels.
func (p ProjectForgeIssues) ManagedLabels(current, desired []string) []string {
	out := []string{}
	for _, l := range current {
		managed := false
		for _, a := range p.AllowedLabels {
			if l == a {
				managed = true
				break
			}
		}
		if !managed {
			out = append(out, l)
		}
	}
	for _, l := range desired {
		found := false
		for _, a := range out {
			if a == l {
				found = true
				break
			}
		}
		if !found {
			out = append(out, l)
		}
	}
	return out
}
