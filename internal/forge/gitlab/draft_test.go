package gitlab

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

// GitHub #1137. The answers have the shapes of docs.gitlab.com/api/discussions/,
// /api/pipelines/, /api/jobs/ and /api/merge_requests/.

type routes = map[string]func(http.ResponseWriter, *http.Request)

func ok(body string) func(http.ResponseWriter, *http.Request) { return answer(200, []byte(body)) }

func TestReadChangeRequest1137(t *testing.T) {
	mr := `{"iid":%d,"state":"opened","draft":true,"sha":"abc","web_url":"https://gitlab.example.org/acme/team/app/-/merge_requests/1","source_branch":"fix","source_project_id":%d,"target_project_id":4}`
	p, _ := newFake(t, routes{
		"GET " + proj + "/merge_requests/1": ok(fmt.Sprintf(mr, 1, 4)),
		"GET " + proj + "/merge_requests/2": ok(fmt.Sprintf(mr, 2, 9)), // from a fork
		"GET " + proj + "/merge_requests/3": ok(fmt.Sprintf(mr, 4, 4)),
	})
	got, err := p.ReadChangeRequest(context.Background(), repo1137, 1)
	require.NoError(t, err)
	require.Equal(t, forge.ChangeRequest{URL: "https://gitlab.example.org/acme/team/app/-/merge_requests/1", Open: true, Draft: true, Branch: "fix", HeadSHA: "abc"}, got)
	got, err = p.ReadChangeRequest(context.Background(), repo1137, 2)
	require.NoError(t, err)
	require.Empty(t, got.Branch, "a branch of a fork is not the mission's")
	_, err = p.ReadChangeRequest(context.Background(), repo1137, 3)
	require.Error(t, err)
}

func note(author int, body, more string) string {
	return fmt.Sprintf(`{"id":1,"type":null,"body":%q,"author":{"id":%d,"username":"u%d"},"created_at":"2026-12-25T10:0%d:00.000Z","system":false,"internal":false%s}`, body, author, author, author, more)
}

func TestOpenNotes1137(t *testing.T) {
	const open, done = `,"resolvable":true,"resolved":false`, `,"resolvable":true,"resolved":true`
	discussions := strings.Join([]string{
		`{"id":"a","individual_note":true,"notes":[` + note(5, "Tighten it.", open) + `]}`,
		`{"id":"b","individual_note":false,"notes":[` + note(5, "Why this?", open+`,"position":{"new_path":"tap.txt","new_line":3,"old_path":"tap.txt","old_line":null}`) + `,` + note(6, "I agree.", open) + `]}`,
		`{"id":"c","individual_note":false,"notes":[` + note(5, "SETTLED", done) + `]}`,
		`{"id":"d","individual_note":true,"notes":[` + note(5, "STAFF ONLY", `,"internal":true`) + `]}`,
		`{"id":"e","individual_note":true,"notes":[` + note(5, "added 1 commit", `,"system":true`) + `]}`,
		`{"id":"f","individual_note":true,"notes":[` + note(9, forge.RoundMarker+" the last round", "") + `]}`,
		`{"id":"g","individual_note":true,"notes":[` + note(7, forge.RoundMarker+" copied by a stranger", "") + `]}`,
	}, ",")
	p, _ := newFake(t, routes{
		"GET " + proj + "/merge_requests/1/discussions": ok("[" + discussions + "]"),
		"GET /api/v4/user":               ok(`{"id":9}`),
		"GET " + proj + "/members/all/5": ok(`{"id":5,"access_level":30}`),
		"GET " + proj + "/members/all/6": ok(`{"id":6,"access_level":20}`),
		"GET " + proj + "/members/all/7": answer(500, nil),
	})
	got, more, err := p.OpenNotes(context.Background(), repo1137, 1)
	require.NoError(t, err)
	require.True(t, more, "an internal comment was left out silently")
	var seen []string
	for _, n := range got {
		seen = append(seen, fmt.Sprintf("%s:%d %q thread=%t trusted=%t", n.Path, n.Line, n.Body, n.Thread, n.Trusted))
	}
	require.Equal(t, []string{
		`:0 "Tighten it." thread=false trusted=true`,
		`tap.txt:3 "Why this?\n\nAnswer: I agree." thread=true trusted=false`,
		fmt.Sprintf(`:0 %q thread=false trusted=false`, forge.RoundMarker+" copied by a stranger"),
	}, seen)
}

// The oldest come first, so a list that was cut lacks the newest.
func TestOpenNotes1137_TooManyIsAnError(t *testing.T) {
	p, f := newFake(t, routes{"GET " + proj + "/merge_requests/1/discussions": answer(200, []byte(`[{"id":"a","notes":[]}]`), "X-Next-Page", "2")})
	_, _, err := p.OpenNotes(context.Background(), repo1137, 1)
	require.ErrorContains(t, err, "more than 1000 discussions")
	require.Len(t, f.calls, maxNotePages)
}

func job(id int, name, status, started, finished, more string) string {
	return fmt.Sprintf(`{"id":%d,"name":%q,"stage":"test","status":%q,"allow_failure":false,"started_at":"2026-12-25T10:%s:00.000Z","finished_at":"2026-12-25T10:%s:00.000Z"%s}`, id, name, status, started, finished, more)
}

func checksFake(t *testing.T, more routes) (*Provider, *fakeGitLab) {
	r := routes{
		"GET " + proj + "/pipelines":                  ok(`[{"id":12,"sha":"head","ref":"fix","source":"push","status":"failed"},{"id":10,"sha":"head","ref":"fix","source":"push","status":"failed"}]`),
		"GET " + proj + "/merge_requests/1/pipelines": ok(`[{"id":14,"sha":"m1","ref":"refs/merge-requests/1/merge","status":"failed"},{"id":13,"sha":"m0","ref":"refs/merge-requests/1/merge","status":"failed"},{"id":12,"sha":"head","ref":"fix","status":"failed"},{"id":3,"sha":"old","ref":"fix","status":"failed"}]`),
		"GET " + proj + "/repository/commits/m1":      ok(`{"id":"m1","parent_ids":["base","head"]}`),
		"GET " + proj + "/repository/commits/m0":      ok(`{"id":"m0","parent_ids":["base","old"]}`),
		"GET " + proj + "/pipelines/12/jobs": ok("[" + strings.Join([]string{
			job(25, "summary", "failed", "21", "22", ""), // after the cancellation
			job(24, "lint", "canceled", "10", "20", ""),
			job(23, "optional", "failed", "10", "11", `,"allow_failure":true`),
			job(22, "unit", "failed", "10", "12", `,"failure_reason":"script_failure"`),
			job(21, "build", "success", "09", "10", ""),
			`{"id":20,"name":"deploy","stage":"d","status":"running","started_at":"2026-12-25T10:30:00Z","finished_at":null}`,
		}, ",") + "]"),
		"GET " + proj + "/pipelines/14/jobs": ok("[]"),
		"GET " + proj + "/jobs/22/trace":     ok("section_start:1:step_script\r\x1b[0K\x1b[32;1m$ go test\x1b[0;m\n--- FAIL: TestTap\nsection_end:2:step_script\r\x1b[0KCleaning up project directory and file based variables\nERROR: Job failed: exit status 1\n"),
	}
	for k, v := range more {
		r[k] = v
	}
	return newFake(t, r)
}

func TestFailedChecks1137(t *testing.T) {
	p, f := checksFake(t, nil)
	got, err := p.FailedChecks(context.Background(), repo1137, 1, "head")
	require.NoError(t, err)
	require.Len(t, got.Failed, 2)
	require.Equal(t, "pipeline 14", got.Failed[0].Name, "a failed pipeline whose jobs do not show it must not read as clean")
	unit := got.Failed[1]
	require.Equal(t, []string{"unit", "failure", "Stage test, reason script_failure", ""}, []string{unit.Name, unit.Conclusion, unit.Summary, unit.LogProblem})
	require.Equal(t, "$ go test\n--- FAIL: TestTap", unit.Log)
	require.Equal(t, []int{7, 2, 1}, []int{got.Examined, got.Cancelled, got.Running})
	require.False(t, got.More)
	for _, c := range f.calls {
		require.NotContains(t, c.RawPath, "/pipelines/10/", "an older run of the same branch counts no more")
		require.NotContains(t, c.RawPath, "/pipelines/13/", "a pipeline of another head was read")
	}
}

// What the token may not read is never clean.
func TestFailedChecks1137_UnreadIsNotClean(t *testing.T) {
	forbidden := answer(403, []byte(`{"message":"INJECTED"}`))
	for _, path := range []string{"/pipelines", "/merge_requests/1/pipelines", "/pipelines/12/jobs"} {
		p, _ := checksFake(t, routes{"GET " + proj + path: forbidden})
		_, err := p.FailedChecks(context.Background(), repo1137, 1, "head")
		require.ErrorContains(t, err, "403", path)
		require.NotContains(t, err.Error(), "INJECTED")
	}
	p, _ := checksFake(t, routes{"GET " + proj + "/repository/commits/m1": forbidden, "GET " + proj + "/jobs/22/trace": forbidden})
	got, err := p.FailedChecks(context.Background(), repo1137, 1, "head")
	require.NoError(t, err)
	require.True(t, got.More, "a pipeline that could not be told was left out silently")
	require.Equal(t, "it could not be read: status 403", got.Failed[0].LogProblem)
}

// GitLab with object storage sends the reader of a log to another host.
func TestJobLog1137_TheTokenStaysWithGitLab(t *testing.T) {
	var asked http.Header
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.Header.Clone()
		_, _ = io.WriteString(w, "--- FAIL: TestTap\n")
	}))
	defer storage.Close()
	p, _ := checksFake(t, routes{"GET " + proj + "/jobs/22/trace": answer(302, nil, "Location", storage.URL+"/log?X-Amz-Signature=SIGNED")})
	client := storage.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // as the guarded one
	p.httpClient = client
	log, err := p.jobLog(context.Background(), repo1137, 22)
	require.NoError(t, err)
	require.Equal(t, "--- FAIL: TestTap", log)
	require.NotNil(t, asked)
	require.Empty(t, asked.Get("PRIVATE-TOKEN"), "the token went to the log's host")

	p, _ = checksFake(t, routes{"GET " + proj + "/jobs/22/trace": answer(302, nil, "Location", "http://evil.example/log?X-Amz-Signature=SIGNED")})
	p.httpClient = client
	_, err = p.jobLog(context.Background(), repo1137, 22)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "SIGNED")
}

// GitHub #1137: storage gives a download a signed address; no error may quote it.
func TestDownloadErrorsHoldNoSignedAddress1137(t *testing.T) {
	for _, target := range []string{"http://storage.test/a?sig=SECRET", "https://127.0.0.1:1/a?sig=SECRET"} {
		p, _ := newFake(t, routes{"GET " + proj + "/jobs/5/artifacts": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", target)
			w.WriteHeader(http.StatusFound)
		}})
		p.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse } // as the real client
		_, err := p.FetchCIArtifact(context.Background(), repo1137, 5, 10)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "SECRET")
	}
}
