package gitlab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1135 (forge-provider-design.md §10.4a): GitLab pipelines as
// forge.CIReader, measured on GitLab CE 19.7.0 (testdata/ci).

type apiPipeline struct {
	ID         int64      `json:"id"`
	Status     string     `json:"status"`
	SHA        string     `json:"sha"`
	Ref        string     `json:"ref"`
	Source     string     `json:"source"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

type apiJob struct {
	ID            int64      `json:"id"`
	Name          string     `json:"name"`
	Stage         string     `json:"stage"`
	Status        string     `json:"status"`
	AllowFailure  bool       `json:"allow_failure"`
	FailureReason string     `json:"failure_reason"`
	StartedAt     *time.Time `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at"`
	ArtifactsFile *struct {
		Filename string `json:"filename"`
		Size     int64  `json:"size"`
	} `json:"artifacts_file"`
}

// jobConclusions maps a finished job's status to the neutral conclusion.
var jobConclusions = map[string]string{
	"success":  "success",
	"failed":   "failure",
	"canceled": "cancelled",
	"skipped":  "skipped",
}

// mergeRequestRef parses refs/merge-requests/<iid>/head, the ref of a
// pipeline run for a merge request.
func mergeRequestRef(ref string) int {
	rest, ok := strings.CutPrefix(ref, "refs/merge-requests/")
	if !ok {
		return 0
	}
	iid, ok := strings.CutSuffix(rest, "/head")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(iid)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// runURL is the pipeline's page, constructed from the configured host, the
// project path and the numeric id; never the API's web_url or the hook's
// url (forge CI outcomes design §13.2).
func (p *Provider) runURL(repo string, id int64) string {
	return fmt.Sprintf("%s/%s/-/pipelines/%d", p.baseURL, strings.Trim(repo, "/"), id)
}

// FetchCIRun reads a pipeline and its jobs. A pipeline that is not in a
// terminal state (a retry is running) answers forge.ErrCIRunNotFinished,
// so the ingest records no stale outcome (§10.4a, step 1a).
func (p *Provider) FetchCIRun(ctx context.Context, repo string, runID int64) (forge.CIRun, error) {
	var pl apiPipeline
	if _, err := p.getJSON(ctx, "fetch pipeline", fmt.Sprintf("%s/pipelines/%d", projectPath(repo), runID), nil, &pl); err != nil {
		return forge.CIRun{}, err
	}
	conclusion, terminal := pipelineConclusions[pl.Status]
	if !terminal {
		return forge.CIRun{}, fmt.Errorf("%w: pipeline %d is %s", forge.ErrCIRunNotFinished, runID, pl.Status)
	}
	jobs, err := p.pipelineJobs(ctx, repo, runID)
	if err != nil {
		return forge.CIRun{}, err
	}
	run := forge.CIRun{
		URL:          p.runURL(repo, pl.ID),
		RunID:        pl.ID,
		HeadSHA:      pl.SHA,
		Number:       mergeRequestRef(pl.Ref),
		WorkflowName: ciConfigPath + " (" + pl.Source + ")",
		WorkflowPath: ciConfigPath,
		RunAttempt:   1,
		Conclusion:   conclusion,
	}
	if pl.Source == "" {
		run.WorkflowName = ciConfigPath + " (pipeline)"
	}
	if pl.StartedAt != nil {
		run.StartedAt = *pl.StartedAt
	}
	if pl.FinishedAt != nil {
		run.CompletedAt = *pl.FinishedAt
	}
	if run.Number == 0 {
		run.Number = p.mergeRequestAtHead(ctx, repo, pl.SHA)
	}
	for _, j := range jobs {
		cj := forge.CIJob{Name: j.Name, Status: j.Status}
		if c, ok := jobConclusions[j.Status]; ok {
			cj.Status, cj.Conclusion = "completed", c
		}
		run.Jobs = append(run.Jobs, cj)
	}
	return run, nil
}

// pipelineJobs lists a pipeline's jobs, page by page.
func (p *Provider) pipelineJobs(ctx context.Context, repo string, runID int64) ([]apiJob, error) {
	var all []apiJob
	path := fmt.Sprintf("%s/pipelines/%d/jobs", projectPath(repo), runID)
	for page := 1; page <= maxDiffPages; page++ {
		var jobs []apiJob
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		h, err := p.getJSON(ctx, "list pipeline jobs", path, q, &jobs)
		if err != nil {
			return nil, err
		}
		all = append(all, jobs...)
		if !hasNextPage(h, len(jobs)) {
			break
		}
	}
	return all, nil
}

// mergeRequestAtHead finds the merge request a branch pipeline belongs to:
// the open merge requests whose head is sha. Exactly one is the answer;
// two or more (one branch can target several), or none, is 0, since a
// guess would aim a review at the wrong merge request (§10.4a, step 2).
func (p *Provider) mergeRequestAtHead(ctx context.Context, repo, sha string) int {
	if sha == "" {
		return 0
	}
	type mr struct {
		IID   int    `json:"iid"`
		State string `json:"state"`
		SHA   string `json:"sha"`
	}
	var found []int
	path := fmt.Sprintf("%s/repository/commits/%s/merge_requests", projectPath(repo), url.PathEscape(sha))
	for page := 1; page <= maxDiffPages; page++ {
		var mrs []mr
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		h, err := p.getJSON(ctx, "merge requests of a commit", path, q, &mrs)
		if err != nil {
			return 0
		}
		for _, m := range mrs {
			if m.State == "opened" && m.SHA == sha && m.IID > 0 {
				found = append(found, m.IID)
			}
		}
		if !hasNextPage(h, len(mrs)) {
			break
		}
	}
	if len(found) != 1 {
		return 0
	}
	return found[0]
}

// ListCIArtifacts lists one artifact per job with an archive: the job id,
// and the archive's name without ".zip" (its artifacts:name), so an
// artifact_name setting matches as it does on GitHub.
func (p *Provider) ListCIArtifacts(ctx context.Context, repo string, runID int64) ([]forge.CIArtifact, error) {
	jobs, err := p.pipelineJobs(ctx, repo, runID)
	if err != nil {
		return nil, err
	}
	var out []forge.CIArtifact
	for _, j := range jobs {
		if j.ArtifactsFile == nil || j.ArtifactsFile.Filename == "" {
			continue
		}
		out = append(out, forge.CIArtifact{
			ID:        j.ID,
			Name:      strings.TrimSuffix(j.ArtifactsFile.Filename, ".zip"),
			SizeBytes: j.ArtifactsFile.Size,
		})
	}
	return out, nil
}

// FetchCIArtifact downloads a job's archive (a ZIP), refusing anything over
// maxBytes before and while reading, as GitHub's reader does.
func (p *Provider) FetchCIArtifact(ctx context.Context, repo string, artifactID int64, maxBytes int64) ([]byte, error) {
	resp, err := p.openDownload(ctx, fmt.Sprintf("%s/jobs/%d/artifacts", projectPath(repo), artifactID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, errBodyExcerpt))
		return nil, forge.NewStatusError(who+": fetch ci artifact", resp.StatusCode, resp.Header, excerpt(body))
	}
	if maxBytes > 0 && resp.ContentLength > maxBytes {
		return nil, fmt.Errorf("%w: %d bytes > %d", forge.ErrCIArtifactTooLarge, resp.ContentLength, maxBytes)
	}
	limit := maxBytes
	if limit <= 0 {
		limit = maxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read ci artifact: %w", who, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: body exceeded %d bytes", forge.ErrCIArtifactTooLarge, limit)
	}
	return data, nil
}

// openDownload opens a job's artifact or log. An instance with object storage
// answers with a redirect; PRIVATE-TOKEN is a custom header Go would carry to
// the storage host, so the redirect is followed by hand, once, over https, as
// a new request without it. The caller closes the body.
func (p *Provider) openDownload(ctx context.Context, path string) (*http.Response, error) {
	tok := p.token()
	if tok == "" {
		return nil, errNoToken
	}
	resp, err := p.getRaw(ctx, p.apiBase+path, tok)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusTemporaryRedirect {
		return resp, nil
	}
	_ = resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	// The address may carry a signature, so no error quotes it.
	if err != nil || loc.Scheme != "https" || loc.Host == "" {
		return nil, fmt.Errorf("%s: a download redirect was refused: https only", who)
	}
	return p.getRaw(ctx, loc.String(), "")
}

// getRaw sends one GET through the guarded client, with the token only when
// tok is set. The caller closes the body.
func (p *Provider) getRaw(ctx context.Context, u, tok string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: build request: %w", who, err)
	}
	if tok != "" {
		req.Header.Set("PRIVATE-TOKEN", tok)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		if ue := (*url.Error)(nil); errors.As(err, &ue) {
			err = ue.Err // without the address and its query
		}
		return nil, fmt.Errorf("%s: GET %s: %w", who, req.URL.Path, err)
	}
	return resp, nil
}

// VerifyCIAccess checks what it can without a repository: the token is
// valid and holds the api scope, which covers pipelines, jobs and their
// artifacts. A project's own access is the doctor's check (#1138).
func (p *Provider) VerifyCIAccess(ctx context.Context) error {
	return p.VerifyPushAccess(ctx)
}

var _ forge.CIReader = (*Provider)(nil)

// statusStates maps a check's conclusion to a GitLab commit status state.
// GitLab has no neutral state and GitHub counts a neutral check as
// passing, while skipped can block a merge under "pipelines must succeed",
// so neutral posts success and says it is informational (§10.4a, step 4).
var statusStates = map[string]struct{ state, prefix string }{
	"success": {"success", ""},
	"failure": {"failed", ""},
	"neutral": {"success", "Informational: "},
}

// maxStatusDescription is GitLab's limit (measured: 256 characters is a
// 400).
const maxStatusDescription = 255

// CreateCheckRun posts Vornik's status on a commit as a GitLab commit
// status. GitLab statuses carry no annotations; the findings stay in the
// review's discussions. A conclusion outside the table is refused before
// any request: CheckRunSpec documents only these three.
func (p *Provider) CreateCheckRun(ctx context.Context, repo string, spec forge.CheckRunSpec) error {
	m, ok := statusStates[spec.Conclusion]
	if !ok {
		return fmt.Errorf("%s: no commit status for the conclusion %q", who, spec.Conclusion)
	}
	desc := []rune(m.prefix + spec.Title)
	if len(desc) > maxStatusDescription {
		desc = desc[:maxStatusDescription]
	}
	payload := map[string]string{"state": m.state, "name": spec.Name, "description": string(desc)}
	path := fmt.Sprintf("%s/statuses/%s", projectPath(repo), url.PathEscape(spec.HeadSHA))
	resp, body, err := p.call(ctx, http.MethodPost, path, nil, payload)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusCreated {
		return forge.NewStatusError(who+": post commit status", resp.StatusCode, resp.Header, excerpt(body))
	}
	return nil
}

var _ forge.CheckRunPoster = (*Provider)(nil)
