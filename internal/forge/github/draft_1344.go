package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/forgereview"
)

// What is open on a pull request (GitHub #1344; missions design 10.24).

var _ forge.DraftReader = (*Provider)(nil)

const (
	maxCheckPages  = 3
	maxCheckText   = 500 // characters
	actionsAppSlug = "github-actions"
)

// ReadChangeRequest implements forge.DraftReader.
func (p *Provider) ReadChangeRequest(ctx context.Context, repo string, number int) (forge.ChangeRequest, error) {
	path, err := issuePath(repo, number) // the same rules for repository and number
	if err != nil {
		return forge.ChangeRequest{}, err
	}
	var pr struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		State   string `json:"state"`
		Draft   bool   `json:"draft"`
		Head    struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo *struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
	}
	if _, err := p.issueREST(ctx, http.MethodGet, strings.Replace(path, "/issues/", "/pulls/", 1), nil, &pr); err != nil {
		return forge.ChangeRequest{}, err
	}
	if pr.Number != number || pr.Head.SHA == "" {
		return forge.ChangeRequest{}, errors.New("forge/github: the answer is not this pull request")
	}
	cr := forge.ChangeRequest{URL: pr.HTMLURL, Open: pr.State == "open", Draft: pr.Draft, HeadSHA: pr.Head.SHA}
	if pr.Head.Repo != nil && strings.EqualFold(pr.Head.Repo.FullName, repo) {
		cr.Branch = pr.Head.Ref
	}
	return cr, nil
}

// REST does not say whether a thread is resolved.
const openNotesQuery = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){
reviewThreads(last:100){pageInfo{hasPreviousPage} nodes{isResolved path line comments(first:20){pageInfo{hasNextPage} nodes{body createdAt authorAssociation isMinimized}}}}
reviews(last:30){pageInfo{hasPreviousPage} nodes{body state createdAt authorAssociation isMinimized}}
comments(last:50){pageInfo{hasPreviousPage} nodes{body createdAt authorAssociation isMinimized viewerDidAuthor}}}}}`

type gqlNote struct {
	Body              string    `json:"body"`
	State             string    `json:"state"`
	CreatedAt         time.Time `json:"createdAt"`
	AuthorAssociation string    `json:"authorAssociation"`
	IsMinimized       bool      `json:"isMinimized"`
	ViewerDidAuthor   bool      `json:"viewerDidAuthor"`
}

func (n gqlNote) neutral() forge.ReviewNote {
	return forge.ReviewNote{Body: strings.TrimSpace(n.Body), At: n.CreatedAt, Trusted: forgereview.IsTrustedAssociation(n.AuthorAssociation)}
}

type gqlPage struct {
	HasPreviousPage bool `json:"hasPreviousPage"`
	HasNextPage     bool `json:"hasNextPage"`
}

// OpenNotes implements forge.DraftReader.
func (p *Provider) OpenNotes(ctx context.Context, repo string, number int) ([]forge.ReviewNote, bool, error) {
	if _, err := issuePath(repo, number); err != nil {
		return nil, false, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	var answer struct {
		Errors []struct {
			Type string `json:"type"`
		} `json:"errors"`
		Data struct {
			Repository struct {
				PullRequest *struct {
					ReviewThreads struct {
						PageInfo gqlPage `json:"pageInfo"`
						Nodes    []struct {
							IsResolved bool   `json:"isResolved"`
							Path       string `json:"path"`
							Line       int    `json:"line"`
							Comments   struct {
								PageInfo gqlPage   `json:"pageInfo"`
								Nodes    []gqlNote `json:"nodes"`
							} `json:"comments"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
					Reviews, Comments struct {
						PageInfo gqlPage   `json:"pageInfo"`
						Nodes    []gqlNote `json:"nodes"`
					}
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	payload := map[string]any{"query": openNotesQuery, "variables": map[string]any{"owner": owner, "name": name, "number": number}}
	if err := p.graphQL(ctx, payload, &answer); err != nil {
		return nil, false, err
	}
	pr := answer.Data.Repository.PullRequest
	if len(answer.Errors) > 0 || pr == nil { // a part of an answer is not an answer
		kind := "no such pull request"
		if len(answer.Errors) > 0 {
			kind = answer.Errors[0].Type
		}
		return nil, false, fmt.Errorf("forge/github: the comments could not be read (%s)", kind)
	}
	more := pr.ReviewThreads.PageInfo.HasPreviousPage || pr.Reviews.PageInfo.HasPreviousPage || pr.Comments.PageInfo.HasPreviousPage
	var notes []forge.ReviewNote
	for _, th := range pr.ReviewThreads.Nodes {
		if th.IsResolved {
			continue
		}
		note := forge.ReviewNote{Path: th.Path, Line: th.Line, Thread: true}
		var parts []string
		for _, c := range th.Comments.Nodes {
			n := c.neutral()
			if c.IsMinimized || n.Body == "" {
				continue
			}
			// One writer without write access makes the whole thread theirs.
			note.Trusted = n.Trusted && (note.Trusted || len(parts) == 0)
			parts, note.At = append(parts, n.Body), n.At
		}
		more = more || th.Comments.PageInfo.HasNextPage
		if note.Body = strings.Join(parts, "\n\nAnswer: "); note.Body != "" {
			notes = append(notes, note)
		}
	}
	for _, r := range pr.Reviews.Nodes {
		if n := r.neutral(); n.Body != "" && !r.IsMinimized && r.State != "DISMISSED" && r.State != "PENDING" {
			notes = append(notes, n)
		}
	}
	for _, c := range pr.Comments.Nodes {
		if n := c.neutral(); n.Body != "" && !c.IsMinimized && (!c.ViewerDidAuthor || !strings.Contains(n.Body, forge.RoundMarker)) {
			notes = append(notes, n)
		}
	}
	slices.SortStableFunc(notes, func(a, b forge.ReviewNote) int { return a.At.Compare(b.At) })
	return notes, more, nil
}

// graphQL sends one read. An Enterprise Server has it beside its REST API:
// https://host/api/v3 and https://host/api/graphql.
func (p *Provider) graphQL(ctx context.Context, payload, out any) error {
	_, err := p.callJSON(ctx, http.MethodPost, strings.TrimSuffix(p.apiBaseURL, "/v3")+"/graphql", payload, out)
	return err
}

// FailedChecks implements forge.DraftReader.
func (p *Provider) FailedChecks(ctx context.Context, repo string, _ int, sha string) (forge.CheckReport, error) {
	var report forge.CheckReport
	if err := forge.ValidateIssueRepo(repo); err != nil {
		return report, err
	}
	type run struct {
		ID          int64     `json:"id"`
		Name        string    `json:"name"`
		Status      string    `json:"status"`
		Conclusion  string    `json:"conclusion"`
		StartedAt   time.Time `json:"started_at"`
		CompletedAt time.Time `json:"completed_at"`
		Suite       struct {
			ID int64 `json:"id"`
		} `json:"check_suite"`
		App struct {
			Slug string `json:"slug"`
		} `json:"app"`
		Output struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
		} `json:"output"`
	}
	var runs []run
	for page := 1; page <= maxCheckPages; page++ {
		var list struct {
			Total int   `json:"total_count"`
			Runs  []run `json:"check_runs"`
		}
		path := fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=100&page=%d", repo, url.PathEscape(sha), page)
		if _, err := p.issueREST(ctx, http.MethodGet, path, nil, &list); err != nil {
			return report, err
		}
		runs = append(runs, list.Runs...)
		if report.More = len(runs) < list.Total; !report.More || len(list.Runs) == 0 {
			break
		}
	}
	report.Examined = len(runs)
	firstCancel := map[int64]time.Time{} // by suite
	for _, r := range runs {
		if first, seen := firstCancel[r.Suite.ID]; r.Conclusion == "cancelled" && (!seen || r.CompletedAt.Before(first)) {
			firstCancel[r.Suite.ID] = r.CompletedAt
		}
	}
	logs := 0
	for _, r := range runs {
		cancel, cancelled := firstCancel[r.Suite.ID]
		switch {
		case r.Status != "completed":
			report.Running++
		case r.Conclusion == "cancelled":
			report.Cancelled++
		case r.Conclusion != "failure" && r.Conclusion != "timed_out" && r.Conclusion != "startup_failure":
		case cancelled && r.StartedAt.After(cancel):
			// The summary job of a cancelled run: red only because of the cancel (#1341).
			report.Cancelled++
		default:
			f := forge.FailedCheck{Name: forge.TailRunes(r.Name, 200), Conclusion: r.Conclusion}
			f.Summary = forge.TailRunes(strings.TrimSpace(r.Output.Title+"\n"+r.Output.Summary), maxCheckText)
			switch {
			case r.App.Slug != actionsAppSlug:
				f.LogProblem = "it is not a GitHub Actions job"
			case logs == forge.MaxFailedLogs:
				f.LogProblem = fmt.Sprintf("only the logs of the first %d were read", forge.MaxFailedLogs)
			default:
				logs++
				log, err := p.jobLog(ctx, repo, r.ID)
				if err != nil {
					f.LogProblem = "it could not be read: " + err.Error()
				}
				f.Log = log
			}
			report.Failed = append(report.Failed, f)
		}
	}
	return report, nil
}

// jobLog is the end of one Actions job's log. GitHub answers with an address
// that carries its own signature; the App's token is not sent there.
func (p *Provider) jobLog(ctx context.Context, repo string, id int64) (string, error) {
	tok, err := p.token(ctx)
	if err != nil {
		return "", err
	}
	req, err := p.newReq(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/actions/jobs/%d/logs", p.apiBaseURL, repo, id), nil, tok)
	if err != nil {
		return "", err
	}
	client := *p.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("the request failed")
	}
	_ = resp.Body.Close()
	at, err := resp.Location()
	if err != nil {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	if at.Scheme != "https" && at.Scheme != req.URL.Scheme {
		return "", errors.New("its address is not https")
	}
	if req, err = http.NewRequestWithContext(ctx, http.MethodGet, at.String(), nil); err != nil {
		return "", errors.New("its address is not valid")
	}
	if resp, err = client.Do(req); err != nil { // the error names the signed address
		return "", errors.New("the request to its address failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d at its address", resp.StatusCode)
	}
	end, err := forge.LogEnd(resp.Body)
	if err != nil {
		return "", err
	}
	return logExcerpt(string(end)), nil
}

var logNoise = regexp.MustCompile(`(?m)^\x{FEFF}?\d{4}-\d\d-\d\dT[\d:.]+Z ?|\x1b\[[0-9;]*[A-Za-z]`)

// logExcerpt is the text up to the last error line: what follows it is the
// cleaning up of the job.
func logExcerpt(log string) string {
	log = logNoise.ReplaceAllString(strings.ToValidUTF8(log, "\uFFFD"), "")
	if at := strings.LastIndex(log, "##[error]"); at >= 0 {
		if end := strings.IndexByte(log[at:], '\n'); end >= 0 {
			log = log[:at+end]
		}
	}
	return forge.TailRunes(strings.TrimSpace(log), forge.MaxLogExcerpt)
}
