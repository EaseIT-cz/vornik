package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1344; missions design 10.24.

func answer1344(t *testing.T, answers map[string]string) *Provider {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := answers[r.Method+" "+r.URL.Path]
		if !ok {
			http.Error(w, `{}`, http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return testProvider(srv.URL)
}

func TestReadChangeRequest1344(t *testing.T) {
	const pr = `{"number":41,"html_url":"https://github.com/o/r/pull/41","state":"%s","draft":true,"head":{"ref":"b","sha":"abc","repo":%s}}`
	for name, tc := range map[string]struct{ state, repo, branch string }{
		"its own branch":      {"open", `{"full_name":"O/r"}`, "b"},
		"a fork's branch":     {"open", `{"full_name":"evil/r"}`, ""},
		"a fork that is gone": {"open", `null`, ""},
		"closed":              {"closed", `{"full_name":"o/r"}`, "b"},
	} {
		p := answer1344(t, map[string]string{"GET /repos/o/r/pulls/41": fmt.Sprintf(pr, tc.state, tc.repo)})
		got, err := p.ReadChangeRequest(context.Background(), "o/r", 41)
		require.NoError(t, err, name)
		require.Equal(t, forge.ChangeRequest{URL: "https://github.com/o/r/pull/41", Open: tc.state == "open", Draft: true, Branch: tc.branch, HeadSHA: "abc"}, got, name)
	}
	_, err := answer1344(t, map[string]string{"GET /repos/o/r/pulls/41": `{}`}).ReadChangeRequest(context.Background(), "o/r", 41)
	require.Error(t, err, "an answer without a pull request")
	_, err = answer1344(t, nil).ReadChangeRequest(context.Background(), "o/r/../x", 41)
	require.Error(t, err)
}

func TestOpenNotes1344(t *testing.T) {
	note := func(body, at, more string) string {
		return fmt.Sprintf(`{"body":%q,"createdAt":"2026-12-25T%s:00:00Z"%s}`, body, at, more)
	}
	p := answer1344(t, map[string]string{"POST /graphql": `{"data":{"repository":{"pullRequest":{
		"reviewThreads":{"pageInfo":{"hasPreviousPage":true},"nodes":[
			{"isResolved":true,"comments":{"nodes":[` + note("settled", "01", "") + `]}},
			{"isResolved":false,"path":"a.go","line":4,"comments":{"nodes":[` + note("why?", "05", `,"authorAssociation":"OWNER"`) + `,` + note("evil", "06", `,"authorAssociation":"NONE"`) + `]}}]},
		"reviews":{"nodes":[` + note("", "01", "") + `,` + note("old review", "02", `,"state":"DISMISSED"`) + `,` + note("a review", "03", `,"state":"COMMENTED"`) + `]},
		"comments":{"nodes":[` + note("hidden", "01", `,"isMinimized":true`) + `,` + note(forge.RoundMarker+"mine", "01", `,"viewerDidAuthor":true`) + `,` +
		note(forge.RoundMarker+"pretends", "04", "") + `,` + note("the App's review", "02", `,"viewerDidAuthor":true,"authorAssociation":"MEMBER"`) + `]}}}}}`})
	notes, more, err := p.OpenNotes(context.Background(), "o/r", 41)
	require.NoError(t, err)
	require.True(t, more)
	var got []string
	for _, n := range notes {
		got = append(got, fmt.Sprintf("%s|%s:%d|thread %t|trusted %t", n.Body, n.Path, n.Line, n.Thread, n.Trusted))
	}
	require.Equal(t, []string{
		"the App's review|:0|thread false|trusted true",
		"a review|:0|thread false|trusted false",
		forge.RoundMarker + "pretends|:0|thread false|trusted false",
		"why?\n\nAnswer: evil|a.go:4|thread true|trusted false",
	}, got)

	for _, partial := range []string{`{"errors":[{"type":"FORBIDDEN"}],"data":{"repository":{"pullRequest":{}}}}`, `{"data":{"repository":{"pullRequest":null}}}`} {
		_, _, err = answer1344(t, map[string]string{"POST /graphql": partial}).OpenNotes(context.Background(), "o/r", 41)
		require.ErrorContains(t, err, "could not be read", "a part of an answer must not pass as no comments")
	}
	enterprise := answer1344(t, map[string]string{"POST /api/graphql": `{"data":{"repository":{"pullRequest":{}}}}`})
	enterprise.apiBaseURL += "/api/v3"
	_, _, err = enterprise.OpenNotes(context.Background(), "o/r", 41)
	require.NoError(t, err)
}

// On #1341 eight checks were cancelled, and the summary job failed because of it.
func TestFailedChecks1344(t *testing.T) {
	run := func(id int, conclusion, start, end string, suite int, app string) string {
		return fmt.Sprintf(`{"id":%d,"name":"c%d","status":"completed","conclusion":%q,"started_at":"2026-12-25T00:%s:00Z","completed_at":"2026-12-25T00:%s:00Z","check_suite":{"id":%d},"app":{"slug":%q},"output":{"title":"T"}}`,
			id, id, conclusion, start, end, suite, app)
	}
	runs := []string{
		run(1, "failure", "10", "12", 1, "github-actions"), // before anything was cancelled
		run(2, "cancelled", "10", "20", 1, "github-actions"),
		run(3, "failure", "21", "22", 1, "github-actions"), // the summary job
		run(4, "failure", "21", "22", 2, "other-ci"),       // another suite
		run(5, "timed_out", "10", "11", 1, "github-actions"),
		run(6, "skipped", "10", "11", 1, "github-actions"),
		run(7, "success", "10", "11", 1, "github-actions"),
		`{"id":8,"name":"c8","status":"in_progress","conclusion":null,"started_at":null,"check_suite":{"id":1}}`,
	}
	p := answer1344(t, map[string]string{"GET /repos/o/r/commits/abc/check-runs": fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, len(runs), strings.Join(runs, ","))})
	got, err := p.FailedChecks(context.Background(), "o/r", 41, "abc")
	require.NoError(t, err)
	require.Equal(t, []int{8, 2, 1}, []int{got.Examined, got.Cancelled, got.Running})
	require.False(t, got.More)
	var failed []string
	for _, f := range got.Failed {
		failed = append(failed, f.Name+" "+f.Conclusion+" "+f.LogProblem)
	}
	require.Equal(t, []string{"c1 failure it could not be read: status 403", "c4 failure it is not a GitHub Actions job", "c5 timed_out it could not be read: status 403"}, failed)

	_, err = answer1344(t, nil).FailedChecks(context.Background(), "o/r", 41, "abc")
	require.Error(t, err, "checks that cannot be read are not clean")
}

// Failed checks of other systems have no log and use up none of the five.
func TestFailedChecks1344_OtherSystemsDoNotUseTheLogs(t *testing.T) {
	var runs []string
	for i := range 11 {
		app := "other-ci"
		if i >= 5 {
			app = "github-actions"
		}
		runs = append(runs, fmt.Sprintf(`{"id":%d,"name":"c%d","status":"completed","conclusion":"failure","app":{"slug":%q}}`, i, i, app))
	}
	p := answer1344(t, map[string]string{"GET /repos/o/r/commits/abc/check-runs": fmt.Sprintf(`{"total_count":11,"check_runs":[%s]}`, strings.Join(runs, ","))})
	got, err := p.FailedChecks(context.Background(), "o/r", 41, "abc")
	require.NoError(t, err)
	require.Len(t, got.Failed, 11)
	require.Contains(t, got.Failed[5].LogProblem, "status 403", "its log was asked for")
	require.Contains(t, got.Failed[9].LogProblem, "status 403")
	require.Contains(t, got.Failed[10].LogProblem, "only the logs of the first 5")
}

func TestJobLog1344(t *testing.T) {
	var seen http.Header
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header
		_, _ = io.WriteString(w, strings.Repeat("2026-12-25T00:00:00.1Z noise\n", 40_000)+"2026-12-25T00:00:00.1Z \x1b[31m--- FAIL: TestX\x1b[0m\n2026-12-25T00:00:00.1Z ##[error]exit code 1\n2026-12-25T00:00:00.1Z Post job\n")
	}))
	defer store.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NotEmpty(t, r.Header.Get("Authorization"))
		http.Redirect(w, r, store.URL+"/signed", http.StatusFound)
	}))
	defer api.Close()
	log, err := testProvider(api.URL).jobLog(context.Background(), "o/r", 5)
	require.NoError(t, err)
	require.Empty(t, seen.Get("Authorization"), "the App's token went to the log's host")
	require.True(t, strings.HasSuffix(log, "noise\n--- FAIL: TestX\n##[error]exit code 1"), log[len(log)-80:])
	require.LessOrEqual(t, len([]rune(log)), forge.MaxLogExcerpt+1)
}
