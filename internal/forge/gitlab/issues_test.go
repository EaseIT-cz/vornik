package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1137 (forge-provider-design.md §10.5a). The answers have the shapes of
// docs.gitlab.com/api/issues/ and /api/notes/.

const repo1137 = "acme/team/app"

func issueJSON(iid int, more string) string {
	return fmt.Sprintf(`{"id":%d,"iid":%d,"project_id":4,"title":"Tap %d","description":"It drips.","state":"opened","author":{"id":18,"username":"ann"},"assignees":[],"labels":["bug"],"created_at":"2026-12-01T10:00:00.000Z","updated_at":"2026-12-02T10:00:00.000Z","closed_at":null,"user_notes_count":0,"confidential":false%s}`, 100+iid, iid, iid, more)
}

func TestListIssues1137(t *testing.T) {
	list := fmt.Sprintf("[%s,%s,%s]", issueJSON(1, ""), issueJSON(2, `,"assignees":[{"id":1,"username":"bob"}]`), issueJSON(3, `,"confidential":true`))
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){"GET " + proj + "/issues": answer(200, []byte(list), "X-Next-Page", "3")})
	got, err := p.ListIssues(context.Background(), repo1137, forge.IssueFilter{State: "open", Sort: "created", Direction: "asc", Page: 2, Unassigned: true, Labels: []string{"bug", "P1"}, Since: "2026-12-01T00:00:00Z"})
	require.NoError(t, err)
	q, err := url.ParseQuery(f.calls[0].Query)
	require.NoError(t, err)
	require.Equal(t, url.Values{"state": {"opened"}, "order_by": {"created_at"}, "sort": {"asc"}, "page": {"2"}, "per_page": {"30"},
		"assignee_id": {"None"}, "labels": {"bug,P1"}, "updated_after": {"2026-12-01T00:00:00Z"}}, q)
	require.Equal(t, 3, got.NextPage)
	require.Len(t, got.Issues, 3)
	first := got.Issues[0]
	require.Equal(t, []any{1, "Tap 1", "It drips.", "open", "ann", []string{"bug"}}, []any{first.Number, first.Title, first.Body, first.State, first.Author, first.Labels})
	require.Equal(t, []string{"bob"}, got.Issues[1].Assignees)
	secret := got.Issues[2]
	require.True(t, secret.Confidential)
	require.Empty(t, secret.Title+secret.Body, "a confidential issue's text left the provider")
}

func TestListIssues1137_Refusals(t *testing.T) {
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){"GET " + proj + "/issues": answer(403, []byte(`{"message":"INJECTED text"}`))})
	for name, filter := range map[string]forge.IssueFilter{"no such order": {Sort: "comments"}, "two labels in one": {Labels: []string{"a,b"}}} {
		_, err := p.ListIssues(context.Background(), repo1137, filter)
		require.Error(t, err, name)
	}
	_, err := p.ListIssues(context.Background(), "a/../b", forge.IssueFilter{})
	require.Error(t, err)
	require.Empty(t, f.calls)
	_, err = p.ListIssues(context.Background(), repo1137, forge.IssueFilter{})
	require.ErrorContains(t, err, "403")
	require.ErrorContains(t, err, "lacks the scope or the role")
	require.NotContains(t, err.Error(), "INJECTED")
}

func TestGetIssue1137(t *testing.T) {
	notes := `[{"id":1,"body":"Mine too","author":{"id":5,"username":"cid"},"system":false,"internal":false,"created_at":"2026-12-03T10:00:00.000Z"},
{"id":2,"body":"STAFF ONLY","author":{"id":6,"username":"dan"},"system":false,"internal":true,"created_at":"2026-12-03T11:00:00.000Z"},
{"id":3,"body":"changed the description","author":{"id":6,"username":"dan"},"system":true,"internal":false,"created_at":"2026-12-03T11:00:00.000Z"}]`
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/issues/7":       answer(200, []byte(issueJSON(7, `,"user_notes_count":2`))),
		"GET " + proj + "/issues/7/notes": answer(200, []byte(notes)),
		"GET " + proj + "/issues/8":       answer(200, []byte(issueJSON(8, `,"user_notes_count":2,"confidential":true`))),
		"GET " + proj + "/issues/9":       answer(200, []byte(issueJSON(10, ""))),
	})
	ctx := context.Background()
	got, err := p.GetIssue(ctx, repo1137, 7)
	require.NoError(t, err)
	require.Len(t, got.Comments, 1)
	require.Equal(t, "Mine too", got.Comments[0].Body)
	require.True(t, got.CommentsTruncated, "an internal comment was left out silently")
	calls := len(f.calls)
	secret, err := p.GetIssue(ctx, repo1137, 8)
	require.NoError(t, err)
	require.Empty(t, secret.Title+secret.Body)
	require.Empty(t, secret.Comments)
	require.Len(t, f.calls, calls+1, "the comments of a confidential issue were read")
	_, err = p.GetIssue(ctx, repo1137, 9)
	require.ErrorContains(t, err, "identity")
	_, err = p.GetIssue(ctx, repo1137, 11)
	require.ErrorContains(t, err, "may not see it")
}

func TestVerifyIssueAccess1137(t *testing.T) {
	for _, tc := range []struct {
		scopes string
		write  bool
		ok     bool
	}{{`"api"`, true, true}, {`"read_api"`, false, true}, {`"read_api"`, true, false}, {`"read_repository"`, false, false}} {
		p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
			"GET /api/v4/personal_access_tokens/self": answer(200, []byte(`{"active":true,"revoked":false,"scopes":[`+tc.scopes+`]}`))})
		require.Equal(t, tc.ok, p.VerifyIssueAccess(context.Background(), tc.write) == nil, "%+v", tc)
	}
	p, _ := newFake(t, nil)
	require.NoError(t, p.VerifyIssueAccess(context.Background(), true), "unknown scopes are not a failure")
}

func TestProjectFacts1137(t *testing.T) {
	for config, want := range map[string]string{
		``:                             ".gitlab-ci.yml .gitlab",
		`ci/main.yml`:                  ".gitlab-ci.yml .gitlab ci/main.yml",
		`main.yml@group/other`:         ".gitlab-ci.yml .gitlab",
		`https://ci.example/build.yml`: ".gitlab-ci.yml .gitlab",
	} {
		p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){"GET " + proj: answer(200, []byte(`{"id":4,"default_branch":"trunk","ci_config_path":"`+config+`"}`))})
		got, err := p.AutomationPaths(context.Background(), repo1137)
		require.NoError(t, err)
		require.Equal(t, want, strings.Join(got, " "))
		branch, err := p.DefaultBranch(context.Background(), repo1137)
		require.NoError(t, err)
		require.Equal(t, "trunk", branch)
	}
	p, _ := newFake(t, nil)
	_, err := p.AutomationPaths(context.Background(), repo1137)
	require.Error(t, err)

	p, err = New(forge.Config{GitLab: forge.GitLabConfig{BaseURL: "https://example.org:8443/gitlab/"}})
	require.NoError(t, err)
	require.Equal(t, "example.org:8443/gitlab", p.RepoHost())
}
