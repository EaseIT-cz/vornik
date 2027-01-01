package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/forge"
)

// GitLab's issues (GitHub #1137, forge-provider-design.md §10.5a).

var (
	_ forge.IssueReader      = (*Provider)(nil)
	_ forge.BranchReader     = (*Provider)(nil)
	_ forge.AutomationReader = (*Provider)(nil)
)

type apiUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

type apiIssue struct {
	IID          int       `json:"iid"`
	Title        string    `json:"title"`
	Description  string    `json:"description"`
	State        string    `json:"state"`
	Confidential bool      `json:"confidential"`
	Author       apiUser   `json:"author"`
	Assignees    []apiUser `json:"assignees"`
	Labels       []string  `json:"labels"`
	CreatedAt    string    `json:"created_at"`
	UpdatedAt    string    `json:"updated_at"`
	ClosedAt     string    `json:"closed_at"`
	Notes        int       `json:"user_notes_count"`
}

// neutral keeps a confidential issue's title and text back: a merge request or
// a comment made of them can be public.
func (v apiIssue) neutral() forge.Issue {
	out := forge.Issue{Number: v.IID, State: v.State, Author: v.Author.Username, Labels: v.Labels, Confidential: v.Confidential,
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, ClosedAt: v.ClosedAt, CommentCount: v.Notes, Assignees: []string{}}
	if v.State == "opened" {
		out.State = "open"
	}
	for _, a := range v.Assignees {
		out.Assignees = append(out.Assignees, a.Username)
	}
	if !v.Confidential {
		var cut bool
		out.Title, out.Truncated = forge.ClipIssueText(v.Title)
		out.Body, cut = forge.ClipIssueText(v.Description)
		out.Truncated = out.Truncated || cut
	}
	return out
}

// get is one read for issues and drafts.
func (p *Provider) get(ctx context.Context, op, path string, query url.Values, out any) (http.Header, error) {
	return p.send(ctx, op, http.MethodGet, path, query, nil, out)
}

// send is one call for issues and drafts. What a model reads of a refusal is
// the status and its usual cause, never GitLab's own text.
func (p *Provider) send(ctx context.Context, op, method, path string, query url.Values, payload, out any) (http.Header, error) {
	resp, body, err := p.call(ctx, method, path, query, payload)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, forge.NewStatusError(who+": "+op, resp.StatusCode, resp.Header, usualCause(resp.StatusCode))
	}
	if out != nil && json.Unmarshal(body, out) != nil {
		return nil, fmt.Errorf("%s: %s: the answer has another shape", who, op)
	}
	return resp.Header, nil
}

func usualCause(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "the access token is not valid"
	case http.StatusForbidden:
		return "the access token lacks the scope or the role for this, or the project has it switched off"
	case http.StatusNotFound:
		return "it does not exist, or the access token may not see it"
	}
	return "GitLab did not do it"
}

// readPages reads at most limit pages of a list. more: there are others.
func readPages[T any](ctx context.Context, p *Provider, op, path string, query url.Values, limit int) (all []T, more bool, err error) {
	if query == nil {
		query = url.Values{}
	}
	query.Set("per_page", "100")
	for page := 1; page <= limit; page++ {
		query.Set("page", strconv.Itoa(page))
		var items []T
		h, err := p.get(ctx, op, path, query, &items)
		if err != nil {
			return nil, false, err
		}
		all = append(all, items...)
		if !hasNextPage(h, len(items)) {
			return all, false, nil
		}
	}
	return all, true, nil
}

// itemPath is the path of an issue or merge request.
func itemPath(repo, kind string, number int) (string, error) {
	if err := forge.ValidateRepoPath(repo); err != nil {
		return "", err
	}
	if number < 1 {
		return "", errors.New("forge: invalid issue or merge request number")
	}
	return fmt.Sprintf("%s/%s/%d", projectPath(repo), kind, number), nil
}

// validLabels refuses a comma too: GitLab would read two names of it, and only
// the whole was checked.
func validLabels(labels []string) error {
	if slices.ContainsFunc(labels, func(l string) bool { return strings.Contains(l, ",") }) {
		return errors.New("forge: a GitLab label has no comma")
	}
	return forge.ValidateIssueLabels(labels)
}

// ListIssues implements forge.IssueReader.
func (p *Provider) ListIssues(ctx context.Context, repo string, f forge.IssueFilter) (forge.IssueList, error) {
	out := forge.IssueList{Issues: []forge.Issue{}}
	if err := forge.ValidateRepoPath(repo); err != nil {
		return out, err
	}
	f, err := f.Resolve()
	if err != nil {
		return out, err
	}
	if err := validLabels(f.Labels); err != nil {
		return out, err
	}
	q := url.Values{"state": {f.State}, "page": {strconv.Itoa(f.Page)}, "per_page": {strconv.Itoa(f.PerPage)}}
	if f.State == "open" {
		q.Set("state", "opened")
	}
	switch f.Sort {
	case "":
	case "created", "updated":
		q.Set("order_by", f.Sort+"_at")
	default:
		return out, fmt.Errorf("forge: GitLab cannot sort issues by %s", f.Sort)
	}
	if f.Direction != "" {
		q.Set("sort", f.Direction)
	}
	if f.Unassigned {
		q.Set("assignee_id", "None")
	}
	if len(f.Labels) > 0 {
		q.Set("labels", strings.Join(f.Labels, ","))
	}
	if f.Since != "" {
		q.Set("updated_after", f.Since)
	}
	var items []apiIssue
	h, err := p.get(ctx, "list issues", projectPath(repo)+"/issues", q, &items)
	if err != nil {
		return out, err
	}
	out.Scanned = len(items)
	for _, v := range items {
		i := v.neutral()
		out.Truncated = out.Truncated || i.Truncated
		out.Issues = append(out.Issues, i)
	}
	if hasNextPage(h, len(items)) {
		if f.Page < forge.MaxIssuePages {
			out.NextPage = f.Page + 1
		} else {
			out.Truncated, out.PageLimitReached = true, true
		}
	}
	return out, nil
}

func (p *Provider) readIssue(ctx context.Context, repo string, number int) (forge.Issue, error) {
	path, err := itemPath(repo, "issues", number)
	if err != nil {
		return forge.Issue{}, err
	}
	var v apiIssue
	if _, err := p.get(ctx, "read issue", path, nil, &v); err != nil {
		return forge.Issue{}, err
	}
	if v.IID != number {
		return forge.Issue{}, errors.New("forge: issue identity mismatch")
	}
	return v.neutral(), nil
}

type apiNote struct {
	ID         int64     `json:"id"`
	Body       string    `json:"body"`
	Author     apiUser   `json:"author"`
	System     bool      `json:"system"`
	Internal   bool      `json:"internal"`
	CreatedAt  string    `json:"created_at"`
	UpdatedAt  string    `json:"updated_at"`
	Resolvable bool      `json:"resolvable"`
	Resolved   bool      `json:"resolved"`
	Position   *position `json:"position"`
}

type position struct {
	NewPath string `json:"new_path"`
	OldPath string `json:"old_path"`
	NewLine int    `json:"new_line"`
	OldLine int    `json:"old_line"`
}

// allNotes are the first comments of an issue, the oldest first.
func (p *Provider) allNotes(ctx context.Context, repo string, number int) (notes []apiNote, more bool, err error) {
	path, err := itemPath(repo, "issues", number)
	if err != nil {
		return nil, false, err
	}
	q := url.Values{"sort": {"asc"}, "order_by": {"created_at"}, "activity_filter": {"only_comments"}}
	return readPages[apiNote](ctx, p, "read comments", path+"/notes", q, forge.MaxIssueComments/100)
}

// issueNotes are those everybody may read. more: there are others, or some are
// internal.
func (p *Provider) issueNotes(ctx context.Context, repo string, number int) (notes []apiNote, more bool, err error) {
	all, more, err := p.allNotes(ctx, repo, number)
	if err != nil {
		return nil, false, err
	}
	for _, n := range all {
		switch {
		case n.System:
		case n.Internal:
			more = true
		default:
			notes = append(notes, n)
		}
	}
	return notes, more, nil
}

// GetIssue implements forge.IssueReader.
func (p *Provider) GetIssue(ctx context.Context, repo string, number int) (forge.Issue, error) {
	out, err := p.readIssue(ctx, repo, number)
	if err != nil || out.CommentCount == 0 {
		return out, err
	}
	if out.Confidential {
		out.CommentsTruncated = true
		return out, nil
	}
	notes, more, err := p.issueNotes(ctx, repo, number)
	if err != nil {
		return out, err
	}
	out.CommentsTruncated = more
	for _, n := range notes {
		body, cut := forge.ClipIssueText(n.Body)
		out.Truncated = out.Truncated || cut
		out.Comments = append(out.Comments, forge.IssueComment{ID: n.ID, Body: body, Author: n.Author.Username,
			CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, Truncated: cut})
	}
	return out, nil
}

// ListLabels implements forge.IssueReader.
func (p *Provider) ListLabels(ctx context.Context, repo string) (forge.LabelList, error) {
	out := forge.LabelList{Labels: []forge.Label{}}
	if err := forge.ValidateRepoPath(repo); err != nil {
		return out, err
	}
	items, more, err := readPages[forge.Label](ctx, p, "list labels", projectPath(repo)+"/labels", nil, forge.MaxIssuePages)
	if err != nil {
		return out, err
	}
	out.Scanned, out.Truncated = len(items), more
	for _, v := range items {
		var name, text bool
		v.Name, name = forge.ClipIssueText(v.Name)
		v.Description, text = forge.ClipIssueText(v.Description)
		v.Truncated = name || text
		out.Truncated = out.Truncated || v.Truncated
		out.Labels = append(out.Labels, v)
	}
	return out, nil
}

// VerifyIssueAccess implements forge.IssueReader: the token's scopes. What its
// role allows in a project shows at the first call.
func (p *Provider) VerifyIssueAccess(ctx context.Context, write bool) error {
	scopes, known, err := p.tokenScopes(ctx)
	if err != nil || !known || slices.Contains(scopes, "api") || (!write && slices.Contains(scopes, "read_api")) {
		return err
	}
	need := "read_api or api"
	if write {
		need = "api"
	}
	return fmt.Errorf("%s: the access token lacks the scope %s", who, need)
}

// RepoHost implements forge.BranchReader.
func (p *Provider) RepoHost() string {
	_, host, _ := strings.Cut(p.baseURL, "://")
	return host
}

type apiProject struct {
	DefaultBranch string `json:"default_branch"`
	CIConfigPath  string `json:"ci_config_path"`
}

func (p *Provider) readProject(ctx context.Context, repo string) (apiProject, error) {
	var v apiProject
	if err := forge.ValidateRepoPath(repo); err != nil {
		return v, err
	}
	_, err := p.get(ctx, "read project", projectPath(repo), nil, &v)
	return v, err
}

// DefaultBranch implements forge.BranchReader.
func (p *Provider) DefaultBranch(ctx context.Context, repo string) (string, error) {
	v, err := p.readProject(ctx, repo)
	if err == nil && v.DefaultBranch == "" {
		err = errors.New("forge: repository reports no default branch")
	}
	return v.DefaultBranch, err
}

// AutomationPaths implements forge.AutomationReader. A project can name a CI
// file of its own, also one of another project ("file@group/project") or at a
// URL; those two are not in this repository.
func (p *Provider) AutomationPaths(ctx context.Context, repo string) ([]string, error) {
	v, err := p.readProject(ctx, repo)
	if err != nil {
		return nil, err
	}
	paths := []string{ciConfigPath, ".gitlab"}
	if own := strings.TrimPrefix(strings.TrimSpace(v.CIConfigPath), "/"); own != "" && !strings.ContainsAny(own, "@:") {
		paths = append(paths, own)
	}
	return paths, nil
}

var (
	_ forge.IssueWriter    = (*Provider)(nil)
	_ forge.IssueCommenter = (*Provider)(nil)
)

func (p *Provider) updateIssue(ctx context.Context, op, repo string, number int, change map[string]string) error {
	path, err := itemPath(repo, "issues", number)
	if err != nil {
		return err
	}
	_, err = p.send(ctx, op, http.MethodPut, path, nil, change, nil)
	return err
}

func (p *Provider) writeLabels(ctx context.Context, field, repo string, number int, labels []string) error {
	if err := validLabels(labels); err != nil {
		return err
	}
	return p.updateIssue(ctx, "write labels", repo, number, map[string]string{field: strings.Join(labels, ",")})
}

// AddLabels implements forge.IssueWriter. It takes no other label off, also
// where GitLab would (noSibling).
func (p *Provider) AddLabels(ctx context.Context, repo string, number int, labels []string) error {
	if err := validLabels(labels); err != nil {
		return err
	}
	if slices.ContainsFunc(labels, func(l string) bool { return labelScope(l) != "" }) {
		p.issueMu.Lock()
		defer p.issueMu.Unlock()
		issue, err := p.readIssue(ctx, repo, number)
		if err != nil {
			return err
		}
		if err := noSibling(labels, slices.Concat(issue.Labels, labels)); err != nil {
			return err
		}
	}
	return p.writeLabels(ctx, "add_labels", repo, number, labels)
}

// SetLabels implements forge.IssueWriter.
func (p *Provider) SetLabels(ctx context.Context, repo string, number int, labels []string) error {
	if err := noSibling(labels, labels); err != nil {
		return err
	}
	return p.writeLabels(ctx, "labels", repo, number, labels)
}

// AddComment implements forge.IssueCommenter.
func (p *Provider) AddComment(ctx context.Context, repo string, number int, body string) error {
	path, err := itemPath(repo, "issues", number)
	if err != nil {
		return err
	}
	if err := forge.ValidateCommentBody(body); err != nil {
		return err
	}
	_, err = p.send(ctx, "post comment", http.MethodPost, path+"/notes", nil, map[string]string{"body": p.publish(ctx, body)}, nil)
	return err
}

// CloseIssue implements forge.IssueWriter: the reason once, then the close.
func (p *Provider) CloseIssue(ctx context.Context, repo string, number int, s forge.CloseIssueSpec) error {
	marker, body, err := forge.DuplicateComment(repo, number, s)
	if err != nil {
		return err
	}
	p.issueMu.Lock()
	defer p.issueMu.Unlock()
	issue, err := p.readIssue(ctx, repo, number)
	if err != nil {
		return err
	}
	if _, err := p.readIssue(ctx, repo, s.DuplicateOf); err != nil {
		return err
	}
	return p.commentOnceAndClose(ctx, repo, number, issue, marker, body, "duplicate reference")
}

// commentOnceAndClose posts body unless a comment of the token's own user has
// marker, then closes the issue. A closed issue without that comment was closed
// by somebody else and is refused; what names the comment there. Callers hold
// issueMu and have read issue.
func (p *Provider) commentOnceAndClose(ctx context.Context, repo string, number int, issue forge.Issue, marker, body, what string) error {
	self, err := p.selfID(ctx)
	if err != nil {
		return errors.New(who + ": the access token's own user could not be read")
	}
	notes, more, err := p.allNotes(ctx, repo, number)
	if err != nil {
		return err
	}
	if more {
		return fmt.Errorf("forge: cannot verify %s beyond comment cap", what)
	}
	posted := slices.ContainsFunc(notes, func(n apiNote) bool { return n.Author.ID == self && strings.Contains(n.Body, marker) })
	if issue.State == "closed" {
		if !posted {
			return fmt.Errorf("forge: issue already closed without this %s", what)
		}
		return nil
	}
	if !posted {
		path, err := itemPath(repo, "issues", number)
		if err != nil {
			return err
		}
		if _, err := p.send(ctx, "post comment", http.MethodPost, path+"/notes", nil, map[string]string{"body": p.publish(ctx, body)}, nil); err != nil {
			return err
		}
	}
	return p.updateIssue(ctx, "close issue", repo, number, map[string]string{"state_event": "close"})
}
