package gitlab

import (
	"cmp"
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
)

// What is open on a merge request (GitHub #1137, forge-provider-design.md
// §10.5a; missions design 10.24 and 10.25).

var _ forge.DraftReader = (*Provider)(nil)

const (
	maxNotePages   = 10
	maxNoteWriters = 20
	maxPipelines   = 5
	maxMergeRuns   = 3 // merge commits looked at for merged-results pipelines
	maxJobPages    = 5
)

// ReadChangeRequest implements forge.DraftReader.
func (p *Provider) ReadChangeRequest(ctx context.Context, repo string, number int) (forge.ChangeRequest, error) {
	path, err := itemPath(repo, "merge_requests", number)
	if err != nil {
		return forge.ChangeRequest{}, err
	}
	var mr struct {
		IID          int    `json:"iid"`
		State        string `json:"state"`
		Draft        bool   `json:"draft"`
		SHA          string `json:"sha"`
		WebURL       string `json:"web_url"`
		SourceBranch string `json:"source_branch"`
		Source       int64  `json:"source_project_id"`
		Target       int64  `json:"target_project_id"`
	}
	if _, err := p.get(ctx, "read merge request", path, nil, &mr); err != nil {
		return forge.ChangeRequest{}, err
	}
	if mr.IID != number || mr.SHA == "" {
		return forge.ChangeRequest{}, errors.New(who + ": the answer is not this merge request")
	}
	cr := forge.ChangeRequest{URL: mr.WebURL, Open: mr.State == "opened", Draft: mr.Draft, HeadSHA: mr.SHA}
	if mr.Source != 0 && mr.Source == mr.Target {
		cr.Branch = mr.SourceBranch
	}
	return cr, nil
}

type discussion struct {
	Individual bool      `json:"individual_note"`
	Notes      []apiNote `json:"notes"`
}

// state: resolvable when it has a note that can be resolved, open when one of
// those is not, or when there is none.
func (d discussion) state() (resolvable, open bool) {
	for _, n := range d.Notes {
		if n.Resolvable && !n.Resolved {
			return true, true
		}
		resolvable = resolvable || n.Resolvable
	}
	return resolvable, !resolvable
}

// OpenNotes implements forge.DraftReader.
func (p *Provider) OpenNotes(ctx context.Context, repo string, number int) ([]forge.ReviewNote, bool, error) {
	path, err := itemPath(repo, "merge_requests", number)
	if err != nil {
		return nil, false, err
	}
	all, tooMany, err := readPages[discussion](ctx, p, "read comments", path+"/discussions", nil, maxNotePages)
	if err != nil {
		return nil, false, err
	}
	if tooMany { // the oldest come first, so the newest would be missing
		return nil, false, fmt.Errorf("%s: it has more than %d discussions", who, maxNotePages*100)
	}
	self, err := p.selfID(ctx)
	if err != nil {
		return nil, false, errors.New(who + ": the access token's own user could not be read")
	}
	var notes []forge.ReviewNote
	more, writers := false, map[int64]bool{}
	for _, d := range all {
		more = more || slices.ContainsFunc(d.Notes, func(n apiNote) bool { return n.Internal })
		resolvable, open := d.state()
		if !open {
			continue
		}
		d.Notes = slices.DeleteFunc(d.Notes, func(n apiNote) bool {
			return n.System || n.Internal || strings.TrimSpace(n.Body) == "" || (n.Author.ID == self && strings.Contains(n.Body, forge.RoundMarker))
		})
		if len(d.Notes) == 0 {
			continue
		}
		note, err := p.reviewNote(ctx, repo, d, writers)
		if err != nil {
			return nil, false, err
		}
		note.Thread = resolvable && !d.Individual // a person ends it by resolving it
		notes = append(notes, note)
	}
	slices.SortStableFunc(notes, func(a, b forge.ReviewNote) int { return a.At.Compare(b.At) })
	return notes, more, nil
}

// reviewNote is a discussion as one note, as old as its last answer. One writer
// without write access makes all of it theirs.
func (p *Provider) reviewNote(ctx context.Context, repo string, d discussion, writers map[int64]bool) (forge.ReviewNote, error) {
	note := forge.ReviewNote{Trusted: true}
	var parts []string
	for _, n := range d.Notes {
		at, err := time.Parse(time.RFC3339, n.CreatedAt)
		if err != nil {
			return note, fmt.Errorf("%s: a comment has no date", who)
		}
		note.At = at
		note.Trusted = p.mayWrite(ctx, repo, n.Author.ID, writers) && note.Trusted
		parts = append(parts, strings.TrimSpace(n.Body))
		if pos := n.Position; pos != nil && note.Path == "" {
			if note.Path, note.Line = pos.NewPath, pos.NewLine; note.Line == 0 {
				note.Path, note.Line = pos.OldPath, pos.OldLine
			}
		}
	}
	note.Body = strings.Join(parts, "\n\nAnswer: ")
	return note, nil
}

// mayWrite says whether a user has the Developer role or more. A failed answer
// and every user after the first twenty count as no.
func (p *Provider) mayWrite(ctx context.Context, repo string, user int64, known map[int64]bool) bool {
	may, asked := known[user]
	if !asked && len(known) < maxNoteWriters {
		level, err := p.accessLevel(ctx, repo, user)
		may = err == nil && level >= developerAccess
		known[user] = may
	}
	return may
}

type draftPipeline struct {
	ID     int64  `json:"id"`
	SHA    string `json:"sha"`
	Ref    string `json:"ref"`
	Source string `json:"source"`
	Status string `json:"status"`
}

// headPipelines are the newest pipelines of the head commit, one for each ref
// and source. more: some were left out or could not be told.
func (p *Provider) headPipelines(ctx context.Context, repo string, number int, sha string) (found []draftPipeline, more bool, err error) {
	path, err := itemPath(repo, "merge_requests", number)
	if err != nil {
		return nil, false, err
	}
	ofCommit, more, err := readPages[draftPipeline](ctx, p, "list pipelines", projectPath(repo)+"/pipelines", url.Values{"sha": {sha}}, 1)
	if err != nil {
		return nil, false, err
	}
	// The newest hundred are enough: a new push starts new ones.
	ofRequest, _, err := readPages[draftPipeline](ctx, p, "list the merge request's pipelines", path+"/pipelines", nil, 1)
	if err != nil {
		return nil, false, err
	}
	all := ofCommit
	merged := 0
	for _, pl := range ofRequest {
		if slices.ContainsFunc(all, func(o draftPipeline) bool { return o.ID == pl.ID }) {
			continue
		}
		if pl.SHA == sha {
			all = append(all, pl)
			continue
		}
		// A merged-results pipeline runs on a merge commit of the head.
		if !strings.HasPrefix(pl.Ref, "refs/merge-requests/") || strings.HasSuffix(pl.Ref, "/head") || merged == maxMergeRuns {
			continue
		}
		merged++
		var c struct {
			Parents []string `json:"parent_ids"`
		}
		if _, err := p.get(ctx, "read commit", projectPath(repo)+"/repository/commits/"+url.PathEscape(pl.SHA), nil, &c); err != nil {
			more = true
		} else if slices.Contains(c.Parents, sha) {
			all = append(all, pl)
		}
	}
	slices.SortFunc(all, func(a, b draftPipeline) int { return cmp.Compare(b.ID, a.ID) })
	seen := map[string]bool{}
	for _, pl := range all {
		key := pl.Source + " " + pl.Ref
		if pl.Source == "" { // unknown: no pipeline stands for another
			key = fmt.Sprint(pl.ID)
		}
		switch {
		case seen[key]:
		case len(found) == maxPipelines:
			more = true
		default:
			seen[key] = true
			found = append(found, pl)
		}
	}
	return found, more, nil
}

// FailedChecks implements forge.DraftReader: the jobs of the head's pipelines.
func (p *Provider) FailedChecks(ctx context.Context, repo string, number int, sha string) (forge.CheckReport, error) {
	pipelines, more, err := p.headPipelines(ctx, repo, number, sha)
	if err != nil {
		return forge.CheckReport{}, err
	}
	report := forge.CheckReport{More: more}
	logs := 0
	for _, pl := range pipelines {
		jobs, more, err := readPages[apiJob](ctx, p, "list jobs", fmt.Sprintf("%s/pipelines/%d/jobs", projectPath(repo), pl.ID), nil, maxJobPages)
		if err != nil {
			return forge.CheckReport{}, err
		}
		slices.SortFunc(jobs, func(a, b apiJob) int { return cmp.Compare(a.ID, b.ID) })
		part := countJobs(jobs)
		addUnlisted(&part, pl)
		for i, f := range part.Failed {
			if f.job != nil {
				part.Failed[i].FailedCheck = p.failedJob(ctx, repo, *f.job, &logs)
			}
			report.Failed = append(report.Failed, part.Failed[i].FailedCheck)
		}
		report.More = report.More || more
		report.Examined += part.Examined
		report.Cancelled += part.Cancelled
		report.Running += part.Running
	}
	return report, nil
}

// pipelineCount is what one pipeline adds to the report.
type pipelineCount struct {
	Examined, Cancelled, Running int
	Failed                       []failure
}

type failure struct {
	forge.FailedCheck
	job *apiJob // nil for the pipeline itself
}

func countJobs(jobs []apiJob) pipelineCount {
	c := pipelineCount{Examined: len(jobs)}
	var firstCancel *time.Time
	for _, j := range jobs {
		if j.Status == "canceled" && j.FinishedAt != nil && (firstCancel == nil || j.FinishedAt.Before(*firstCancel)) {
			firstCancel = j.FinishedAt
		}
	}
	for i, j := range jobs {
		switch {
		case slices.Contains(quietStatuses, j.Status), j.Status == "failed" && j.AllowFailure:
		case j.Status == "canceled",
			// Red only because others were cancelled (#1341).
			j.Status == "failed" && firstCancel != nil && j.StartedAt != nil && j.StartedAt.After(*firstCancel):
			c.Cancelled++
		case j.Status == "failed":
			c.Failed = append(c.Failed, failure{job: &jobs[i]})
		default:
			c.Running++
		}
	}
	return c
}

// quietStatuses need nobody's attention.
var quietStatuses = []string{"success", "skipped", "manual"}

// addUnlisted adds what a pipeline's status says and its jobs do not show: a
// child pipeline, a status of another system.
func addUnlisted(c *pipelineCount, pl draftPipeline) {
	switch {
	case slices.Contains(quietStatuses, pl.Status):
		return
	case pl.Status == "failed":
		if len(c.Failed)+c.Cancelled > 0 {
			return
		}
		c.Failed = append(c.Failed, failure{FailedCheck: forge.FailedCheck{Name: fmt.Sprintf("pipeline %d", pl.ID), Conclusion: "failure",
			LogProblem: "none of its own jobs failed: a child pipeline, a status of another system or its configuration did"}})
	case pl.Status == "canceled":
		if c.Cancelled > 0 {
			return
		}
		c.Cancelled++
	default:
		if c.Running > 0 {
			return
		}
		c.Running++
	}
	c.Examined++
}

func (p *Provider) failedJob(ctx context.Context, repo string, j apiJob, logs *int) forge.FailedCheck {
	f := forge.FailedCheck{Name: forge.TailRunes(j.Name, 200), Conclusion: "failure",
		Summary: forge.TailRunes("Stage "+j.Stage+", reason "+j.FailureReason, 500)}
	if *logs == forge.MaxFailedLogs {
		f.LogProblem = fmt.Sprintf("only the logs of the first %d were read", forge.MaxFailedLogs)
		return f
	}
	*logs++
	log, err := p.jobLog(ctx, repo, j.ID)
	if err != nil {
		f.LogProblem = "it could not be read: " + err.Error()
	}
	f.Log = log
	return f
}

// jobLog is the end of one job's log. Its errors name no address: one with a
// signature must not reach a model.
func (p *Provider) jobLog(ctx context.Context, repo string, id int64) (string, error) {
	resp, err := p.openDownload(ctx, fmt.Sprintf("%s/jobs/%d/trace", projectPath(repo), id))
	if err != nil {
		return "", errors.New("the request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	end, err := forge.LogEnd(resp.Body)
	if err != nil {
		return "", err
	}
	return logExcerpt(string(end)), nil
}

// Section marks, colours and the runner's time stamps.
var logNoise = regexp.MustCompile(`section_(?:start|end):\d+:[^\r\n\x1b]*|\x1b\[[0-9;]*[A-Za-z]|(?m:^\d{4}-\d\d-\d\dT[\d:.]+Z \d\d[OE][+ ]?)`)

var logGaps = regexp.MustCompile(`[ \t]*[\r\n][\r\n \t]*`)

// logExcerpt is the end of the log without the runner's cleaning up, which
// stands between the last command and "ERROR: Job failed".
func logExcerpt(log string) string {
	log = logNoise.ReplaceAllString(strings.ToValidUTF8(log, "\uFFFD"), "")
	if at := strings.LastIndex(log, "Cleaning up project directory and file based variables"); at >= 0 {
		log = log[:at]
	}
	return forge.TailRunes(strings.TrimSpace(logGaps.ReplaceAllString(log, "\n")), forge.MaxLogExcerpt)
}
