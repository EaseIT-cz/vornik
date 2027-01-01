package gitlab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/forgereview"
)

// errNoToken is returned when the token variable is empty.
var errNoToken = errors.New(who + ": no access token (set the variable forge.gitlab.token_env names in the daemon's secrets)")

// projectPath is the API path of a project addressed by its full path
// (group/subgroup/project), escaped as one segment (§10.2).
func projectPath(repo string) string {
	return "/projects/" + strings.ReplaceAll(url.PathEscape(strings.TrimSpace(repo)), "/", "%2F")
}

// call sends one API request through the credential's pacing gate and
// returns the status and body read through the 1 MiB cap.
func (p *Provider) call(ctx context.Context, method, path string, query url.Values, payload any) (*http.Response, []byte, error) {
	tok := p.token()
	if tok == "" {
		return nil, nil, errNoToken
	}
	u := p.apiBase + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: encode request: %w", who, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: build request: %w", who, err)
	}
	req.Header.Set("PRIVATE-TOKEN", tok)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return forge.DoPaced(p.httpClient, forge.GateFor(p.apiBase+"#"+p.tokenEnv), req, who, maxResponseBytes)
}

// getJSON calls GET path and decodes a 200 answer into out.
func (p *Provider) getJSON(ctx context.Context, op, path string, query url.Values, out any) (http.Header, error) {
	resp, body, err := p.call(ctx, http.MethodGet, path, query, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return resp.Header, forge.NewStatusError(who+": "+op, resp.StatusCode, resp.Header, excerpt(body))
	}
	if err := json.Unmarshal(body, out); err != nil {
		return resp.Header, fmt.Errorf("%s: parse %s: %w", who, op, err)
	}
	return resp.Header, nil
}

func excerpt(b []byte) string {
	if len(b) > errBodyExcerpt {
		return string(b[:errBodyExcerpt]) + "..."
	}
	return string(b)
}

// fileDiff is one file of a merge request diff or a compare.
type fileDiff struct {
	OldPath     string `json:"old_path"`
	NewPath     string `json:"new_path"`
	NewFile     bool   `json:"new_file"`
	DeletedFile bool   `json:"deleted_file"`
	RenamedFile bool   `json:"renamed_file"`
	TooLarge    bool   `json:"too_large"`
	Collapsed   bool   `json:"collapsed"`
	Diff        string `json:"diff"`
}

// unified assembles GitLab's per-file diffs into one unified diff with
// diff --git headers. A file GitLab cut (too large or collapsed) is an
// error: a review of part of a change is the failure the cap exists to
// prevent (#838).
func unified(files []fileDiff) ([]byte, error) {
	var b strings.Builder
	for _, f := range files {
		if f.TooLarge || f.Collapsed {
			return nil, fmt.Errorf("%s: GitLab did not return the diff of %s (too large); not reviewed rather than reviewed in part", who, f.NewPath)
		}
		oldName, newName := "a/"+f.OldPath, "b/"+f.NewPath
		fmt.Fprintf(&b, "diff --git %s %s\n", oldName, newName)
		switch {
		case f.NewFile:
			b.WriteString("new file mode 100644\n")
			oldName = "/dev/null"
		case f.DeletedFile:
			b.WriteString("deleted file mode 100644\n")
			newName = "/dev/null"
		case f.RenamedFile:
			fmt.Fprintf(&b, "rename from %s\nrename to %s\n", f.OldPath, f.NewPath)
		}
		if f.Diff != "" {
			fmt.Fprintf(&b, "--- %s\n+++ %s\n", oldName, newName)
			b.WriteString(f.Diff)
			if !strings.HasSuffix(f.Diff, "\n") {
				b.WriteString("\n")
			}
		}
		if b.Len() > maxResponseBytes {
			return nil, fmt.Errorf("%s: the diff exceeds the %d-byte size cap; not reviewed rather than reviewed in part", who, maxResponseBytes)
		}
	}
	return []byte(b.String()), nil
}

// diffPageSize is the page size for the merge request diffs endpoint.
const diffPageSize = 100

// maxDiffPages bounds the pages read; with the byte cap it bounds the work.
const maxDiffPages = 50

// FetchDiff returns the merge request's whole diff, read page by page from
// GET /projects/:id/merge_requests/:iid/diffs (§10.2).
func (p *Provider) FetchDiff(ctx context.Context, repo string, number int) ([]byte, error) {
	var all []fileDiff
	path := fmt.Sprintf("%s/merge_requests/%d/diffs", projectPath(repo), number)
	for page := 1; ; page++ {
		if page > maxDiffPages {
			return nil, fmt.Errorf("%s: merge request diff has more than %d pages; not reviewed rather than reviewed in part", who, maxDiffPages)
		}
		var files []fileDiff
		q := url.Values{"per_page": {strconv.Itoa(diffPageSize)}, "page": {strconv.Itoa(page)}}
		h, err := p.getJSON(ctx, "fetch diff", path, q, &files)
		if err != nil {
			return nil, err
		}
		all = append(all, files...)
		if !hasNextPage(h, len(files)) {
			break
		}
	}
	return unified(all)
}

// hasNextPage reports whether to ask for the page after one of n items.
// GitLab names the next page in X-Next-Page, empty on the last. When a proxy
// strips the header, "no header" is not "last page": read on until a page
// comes back empty, so a long list is never taken for a whole one (GitHub
// #1174).
func hasNextPage(h http.Header, n int) bool {
	if n == 0 {
		return false
	}
	next, sent := h["X-Next-Page"]
	return !sent || (len(next) > 0 && next[0] != "")
}

// CompareDiff returns the diff between base and head. Its contract: an error
// when base is not an ancestor of head (after a force-push), so the caller
// reviews the whole merge request. GitLab's compare does not say, so the
// merge base is checked first and must be base (§10.2).
func (p *Provider) CompareDiff(ctx context.Context, repo, base, head string) ([]byte, error) {
	var mb struct {
		ID string `json:"id"`
	}
	q := url.Values{"refs[]": {base, head}}
	if _, err := p.getJSON(ctx, "merge base", projectPath(repo)+"/repository/merge_base", q, &mb); err != nil {
		return nil, err
	}
	if mb.ID != base {
		return nil, fmt.Errorf("%s: %s is not an ancestor of %s (merge base %s); review the whole merge request", who, base, head, mb.ID)
	}
	var cmp struct {
		CompareTimeout bool       `json:"compare_timeout"`
		Diffs          []fileDiff `json:"diffs"`
	}
	q = url.Values{"from": {base}, "to": {head}, "straight": {"true"}}
	if _, err := p.getJSON(ctx, "compare", projectPath(repo)+"/repository/compare", q, &cmp); err != nil {
		return nil, err
	}
	if cmp.CompareTimeout {
		return nil, fmt.Errorf("%s: GitLab timed out comparing %s..%s; not reviewed rather than reviewed in part", who, base, head)
	}
	return unified(cmp.Diffs)
}

// PushBranch publishes branch at sha from the local clone, authenticating
// as oauth2:<token>, which GitLab accepts for personal, project and group
// access tokens (§10.2). The token stays out of argv.
func (p *Provider) PushBranch(ctx context.Context, gitDir, _, branch, sha string) error {
	tok := p.token()
	if tok == "" {
		return errNoToken
	}
	return p.push(ctx, gitDir, branch, sha, tok)
}

func gitPush(ctx context.Context, gitDir, branch, sha, token string) error {
	header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("oauth2:"+token))
	return forge.PushToOrigin(ctx, who, gitDir, branch, sha, header)
}

type mergeRequest struct {
	IID          int    `json:"iid"`
	State        string `json:"state"`
	WebURL       string `json:"web_url"`
	TargetBranch string `json:"target_branch"`
	SHA          string `json:"sha"`
}

// HeadSHA returns the merge request's current head commit
// (forge.HeadReader, GitHub #1161).
func (p *Provider) HeadSHA(ctx context.Context, repo string, number int) (string, error) {
	var mr mergeRequest
	path := fmt.Sprintf("%s/merge_requests/%d", projectPath(repo), number)
	if _, err := p.getJSON(ctx, "read merge request", path, nil, &mr); err != nil {
		return "", err
	}
	return mr.SHA, nil
}

// OpenChangeRequest opens a merge request, or returns the open one for the
// same source and target branch (idempotent, §10.2; one from the same source
// into another branch is a different request, GitHub #1174). A draft is the
// "Draft: " title prefix.
func (p *Provider) OpenChangeRequest(ctx context.Context, s forge.ChangeRequestSpec) (string, error) {
	var open []mergeRequest
	q := url.Values{"state": {"opened"}, "source_branch": {s.Head}, "target_branch": {s.Base}}
	if _, err := p.getJSON(ctx, "list merge requests", projectPath(s.Repo)+"/merge_requests", q, &open); err != nil {
		return "", err
	}
	for _, mr := range open {
		if mr.State == "opened" && mr.TargetBranch == s.Base && mr.WebURL != "" {
			return mr.WebURL, nil
		}
	}
	title := s.Title
	if s.Draft && !strings.HasPrefix(title, "Draft:") {
		title = "Draft: " + title
	}
	payload := map[string]any{
		"source_branch": s.Head,
		"target_branch": s.Base,
		"title":         title,
		"description":   p.publish(ctx, s.Body),
	}
	if len(s.Labels) > 0 {
		payload["labels"] = strings.Join(s.Labels, ",")
	}
	resp, body, err := p.call(ctx, http.MethodPost, projectPath(s.Repo)+"/merge_requests", nil, payload)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusCreated {
		return "", forge.NewStatusError(who+": open merge request", resp.StatusCode, resp.Header, excerpt(body))
	}
	var created mergeRequest
	if err := json.Unmarshal(body, &created); err != nil || created.WebURL == "" {
		return "", fmt.Errorf("%s: created merge request has no web_url", who)
	}
	return created.WebURL, nil
}

// PostComment posts a note on the merge request. A note moves no merge
// gate, which is what a report needs.
func (p *Provider) PostComment(ctx context.Context, repo string, number int, body string) error {
	path := fmt.Sprintf("%s/merge_requests/%d/notes", projectPath(repo), number)
	resp, rb, err := p.call(ctx, http.MethodPost, path, nil, map[string]string{"body": p.publish(ctx, body)})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusCreated {
		return forge.NewStatusError(who+": post note", resp.StatusCode, resp.Header, excerpt(rb))
	}
	return nil
}

// maxDiscussions bounds the line comments placed as discussions: each is
// a write, spaced a second apart by the pacing gate, which refuses a write
// queued more than 30 seconds out. The rest are listed in the review note.
const maxDiscussions = 25

// PostReview posts a review the way GitLab can hold one (§10.3, §10.3b):
// each line comment as a discussion at its diff position on the reviewed
// version, then the verdict on the approval (approve, or withdraw Vornik's
// approval for request_changes), then the body as one note. A line comment
// GitLab refuses, or one past the cap, is listed in the note, so none is
// lost; an approval GitLab refuses is said in the note.
func (p *Provider) PostReview(ctx context.Context, repo string, number int, r forge.ReviewSpec) error {
	var unplaced []forge.ReviewLineComment
	if len(r.Comments) > 0 {
		unplaced = p.placeDiscussions(ctx, repo, number, r)
	}
	body := r.Body
	if len(unplaced) > 0 {
		var b strings.Builder
		b.WriteString(body)
		b.WriteString("\n\nFindings not placed on a line:\n\n")
		for _, c := range unplaced {
			fmt.Fprintf(&b, "- `%s:%d`: %s\n", c.Path, c.Line, c.Body)
		}
		body = b.String()
	}
	if line := p.recordVerdict(ctx, repo, number, r); line != "" {
		body += "\n\n" + line
	}
	return p.PostComment(ctx, repo, number, body)
}

// diffVersion is a merge request diff version: its refs and, in the detail,
// its files.
type diffVersion struct {
	ID       int64      `json:"id"`
	HeadSHA  string     `json:"head_commit_sha"`
	BaseSHA  string     `json:"base_commit_sha"`
	StartSHA string     `json:"start_commit_sha"`
	Diffs    []fileDiff `json:"diffs"`
}

// reviewedVersion is the newest diff version whose head is the reviewed
// commit (GitLab keeps one per push). Positions must name that version's
// refs; the newest version's would put a finding on lines the review did
// not read. Nil when no version has that head.
func (p *Provider) reviewedVersion(ctx context.Context, repo string, number int, head string) *diffVersion {
	if head == "" {
		return nil // no reviewed commit: never a guessed version (review 7cb8)
	}
	var vs []diffVersion
	path := fmt.Sprintf("%s/merge_requests/%d/versions", projectPath(repo), number)
	if _, err := p.getJSON(ctx, "list diff versions", path, nil, &vs); err != nil {
		return nil
	}
	for _, v := range vs {
		if v.HeadSHA == head {
			var d diffVersion
			if _, err := p.getJSON(ctx, "read diff version", fmt.Sprintf("%s/%d", path, v.ID), nil, &d); err != nil {
				return nil
			}
			return &d
		}
	}
	return nil
}

// placeDiscussions posts each line comment as a discussion on an added
// line (new_line only: the #801 filter keeps added lines, and a context
// line would need old_line too), with the old path of a renamed file. It
// returns the comments it did not place.
func (p *Provider) placeDiscussions(ctx context.Context, repo string, number int, r forge.ReviewSpec) []forge.ReviewLineComment {
	v := p.reviewedVersion(ctx, repo, number, r.CommitID)
	if v == nil {
		return r.Comments
	}
	oldPath := map[string]string{}
	for _, d := range v.Diffs {
		oldPath[d.NewPath] = d.OldPath
	}
	var unplaced []forge.ReviewLineComment
	path := fmt.Sprintf("%s/merge_requests/%d/discussions", projectPath(repo), number)
	for i, c := range r.Comments {
		if i >= maxDiscussions {
			unplaced = append(unplaced, c)
			continue
		}
		old := oldPath[c.Path]
		if old == "" {
			old = c.Path
		}
		payload := map[string]any{
			"body": p.publish(ctx, c.Body),
			"position": map[string]any{
				"position_type": "text",
				"base_sha":      v.BaseSHA,
				"start_sha":     v.StartSHA,
				"head_sha":      v.HeadSHA,
				"old_path":      old,
				"new_path":      c.Path,
				"new_line":      c.Line,
			},
		}
		resp, _, err := p.call(ctx, http.MethodPost, path, nil, payload)
		if err != nil || resp.StatusCode != http.StatusCreated {
			unplaced = append(unplaced, c)
		}
	}
	return unplaced
}

// recordVerdict applies the review's verdict to the merge request's
// approval and returns a line for the note when GitLab refused it.
// Measured on GitLab CE 19.7.0. Approve answers 201, 401 when this user
// already approved, and 409 when the merge request moved past the sha.
// Unapprove answers 201, or 404 when this user had not approved.
func (p *Provider) recordVerdict(ctx context.Context, repo string, number int, r forge.ReviewSpec) string {
	base := fmt.Sprintf("%s/merge_requests/%d", projectPath(repo), number)
	switch r.Event {
	case forge.ReviewApprove:
		// Never unpinned: an approve without sha approves whatever head is
		// current, which the review may not have read (review 7cb8).
		if r.CommitID == "" {
			return "The approval was not recorded: the review does not name the commit it read."
		}
		resp, _, err := p.call(ctx, http.MethodPost, base+"/approve", nil, map[string]string{"sha": r.CommitID})
		switch {
		case err != nil:
			return "The approval was not recorded: GitLab could not be reached."
		case resp.StatusCode == http.StatusCreated:
			return ""
		case resp.StatusCode == http.StatusUnauthorized:
			// GitLab answers 401 both for "you already approved" and for a
			// token it does not accept, with the same body; only the
			// approval state tells them apart (GitHub #1174).
			var st struct {
				UserHasApproved bool `json:"user_has_approved"`
			}
			_, err := p.getJSON(ctx, "read approvals", base+"/approvals", nil, &st)
			if err != nil {
				return "The approval may not be recorded: GitLab refused it (401), and its approval state could not be read."
			}
			if st.UserHasApproved {
				return ""
			}
			return "The approval was not recorded: GitLab refused it (401), and Vornik's approval is not on the merge request."
		case resp.StatusCode == http.StatusConflict:
			return "The approval was not recorded: the merge request has new commits since the reviewed one."
		default:
			return fmt.Sprintf("The approval was not recorded: GitLab answered %d.", resp.StatusCode)
		}
	case forge.ReviewRequestChanges:
		resp, _, err := p.call(ctx, http.MethodPost, base+"/unapprove", nil, nil)
		switch {
		case err != nil:
			return "An earlier approval by Vornik, if any, was not withdrawn: GitLab could not be reached."
		case resp.StatusCode == http.StatusCreated, resp.StatusCode == http.StatusNotFound:
			return ""
		default:
			return fmt.Sprintf("An earlier approval by Vornik, if any, was not withdrawn: GitLab answered %d.", resp.StatusCode)
		}
	}
	return ""
}

// requiredScopes are the token scopes the provider needs (§10.2).
var requiredScopes = []string{"api", "write_repository"}

// VerifyPushAccess checks the token: it must be valid and carry the api and
// write_repository scopes. The project's access level needs the repository, so
// the doctor checks it (#1138).
func (p *Provider) VerifyPushAccess(ctx context.Context) error {
	scopes, known, err := p.tokenScopes(ctx)
	if err != nil || !known {
		return err
	}
	have := map[string]bool{}
	for _, s := range scopes {
		have[s] = true
	}
	var missing []string
	for _, s := range requiredScopes {
		if !have[s] {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: the access token lacks the scope(s) %s", who, strings.Join(missing, ", "))
	}
	return nil
}

// tokenScopes are the scopes of a valid token. GET /personal_access_tokens/self
// answers for a personal, project or group access token (measured on GitLab
// 19.7.0); an instance that answers 404 leaves the scopes unknown, which is
// not a failure.
func (p *Provider) tokenScopes(ctx context.Context) (scopes []string, known bool, err error) {
	resp, body, err := p.call(ctx, http.MethodGet, "/personal_access_tokens/self", nil, nil)
	if err != nil {
		return nil, false, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, false, nil
	default:
		return nil, false, forge.NewStatusError(who+": verify token", resp.StatusCode, resp.Header, excerpt(body))
	}
	var tok struct {
		Active  *bool    `json:"active"`
		Revoked bool     `json:"revoked"`
		Scopes  []string `json:"scopes"`
	}
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, false, fmt.Errorf("%s: parse token: %w", who, err)
	}
	if tok.Revoked || (tok.Active != nil && !*tok.Active) {
		return nil, false, fmt.Errorf("%s: the access token is revoked or inactive", who)
	}
	return tok.Scopes, true, nil
}

// ReplyInThread posts body as a note in the discussion threadID of merge
// request or issue number (GitHub #1134, §10.3a; measured 201 on both). Every
// mention of the bot's handle is defused first, so a reply cannot address
// Vornik and start another (review f6f6 B1). With no thread it refuses
// rather than post somewhere the asker did not.
func (p *Provider) ReplyInThread(ctx context.Context, repo string, number int, isChangeRequest bool, threadID, body string) error {
	if strings.TrimSpace(threadID) == "" {
		return fmt.Errorf("%s: reply: no thread to answer in", who)
	}
	kind := "issues"
	if isChangeRequest {
		kind = "merge_requests"
	}
	path := fmt.Sprintf("%s/%s/%d/discussions/%s/notes", projectPath(repo), kind, number, url.PathEscape(threadID))
	text := p.publish(ctx, forgereview.DefuseHandle(body, p.mentionHandle()))
	resp, rb, err := p.call(ctx, http.MethodPost, path, nil, map[string]string{"body": text})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusCreated {
		return forge.NewStatusError(who+": post reply", resp.StatusCode, resp.Header, excerpt(rb))
	}
	return nil
}

var _ forge.ThreadReplier = (*Provider)(nil)
