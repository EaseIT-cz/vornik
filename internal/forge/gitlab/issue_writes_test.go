package gitlab

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1137 (forge-provider-design.md §10.5a): the issue tools' writes.

func sent(t *testing.T, s seen) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, json.Unmarshal([]byte(s.Body), &out))
	return out
}

func TestLabelsAndComments1137(t *testing.T) {
	p, f := newFake(t, routes{
		"PUT " + proj + "/issues/7":        ok(issueJSON(7, "")),
		"POST " + proj + "/issues/7/notes": answer(201, []byte(`{"id":1}`)),
	})
	ctx := context.Background()
	require.NoError(t, p.AddLabels(ctx, repo1137, 7, []string{"bug", "P1"}))
	require.Equal(t, map[string]string{"add_labels": "bug,P1"}, sent(t, f.calls[0]))
	require.NoError(t, p.SetLabels(ctx, repo1137, 7, nil))
	require.Equal(t, map[string]string{"labels": ""}, sent(t, f.calls[1]), "an empty set takes every label off")
	require.NoError(t, p.AddComment(ctx, repo1137, 7, "Seen.\n/close"))
	require.Contains(t, sent(t, f.calls[2])["body"], "Seen.\n"+`\/close`)

	calls := len(f.calls)
	require.Error(t, p.AddLabels(ctx, repo1137, 7, []string{"bug,release:1"}), "GitLab would read two labels")
	require.Error(t, p.AddComment(ctx, repo1137, 7, " "))
	require.Error(t, p.AddComment(ctx, repo1137, 7, strings.Repeat("x", forge.MaxIssueTextBytes+1)))
	require.Error(t, p.AddLabels(ctx, "a/../b", 7, []string{"bug"}))
	require.Len(t, f.calls, calls)
}

// closingFake is issue 7 and what was posted on it.
func closingFake(t *testing.T, state string, notes ...map[string]any) (*Provider, *fakeGitLab, *[]map[string]any) {
	all := &notes
	p, f := newFake(t, nil)
	f.routes = routes{
		"GET /api/v4/user": ok(`{"id":9}`),
		"GET " + proj + "/issues/7": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Replace(issueJSON(7, ""), `"opened"`, `"`+state+`"`, 1)))
		},
		"GET " + proj + "/issues/2": ok(issueJSON(2, "")),
		"GET " + proj + "/issues/7/notes": func(w http.ResponseWriter, _ *http.Request) {
			if *all == nil {
				*all = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(*all)
		},
		"POST " + proj + "/issues/7/notes": func(w http.ResponseWriter, r *http.Request) {
			var n map[string]any
			_ = json.NewDecoder(r.Body).Decode(&n)
			n["author"] = map[string]any{"id": 9}
			*all = append(*all, n)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		},
		"PUT " + proj + "/issues/7": func(w http.ResponseWriter, r *http.Request) {
			var change map[string]string
			_ = json.NewDecoder(r.Body).Decode(&change)
			if change["state_event"] == "close" {
				state = "closed"
			}
			_, _ = w.Write([]byte(`{}`))
		},
	}
	return p, f, all
}

func TestCloseIssue1137_PostsTheReasonOnce(t *testing.T) {
	p, f, notes := closingFake(t, "opened")
	spec := forge.CloseIssueSpec{DuplicateOf: 2, Explanation: "Same defect."}
	for range 2 {
		require.NoError(t, p.CloseIssue(context.Background(), repo1137, 7, spec))
	}
	require.Len(t, *notes, 1)
	require.Contains(t, (*notes)[0]["body"], "Duplicate of #2.\n\nSame defect.")
	closes := 0
	for _, c := range f.calls {
		if c.Method == http.MethodPut {
			closes++
		}
	}
	require.Equal(t, 1, closes)
}

func TestCloseIssue1137_Refusals(t *testing.T) {
	spec := forge.CloseIssueSpec{DuplicateOf: 2, Explanation: "Same defect."}
	marker, _, err := forge.DuplicateComment(repo1137, 7, spec)
	require.NoError(t, err)
	forged := map[string]any{"body": marker, "author": map[string]any{"id": 5}}

	p, f, notes := closingFake(t, "closed", forged)
	require.ErrorContains(t, p.CloseIssue(context.Background(), repo1137, 7, spec), "already closed", "somebody else's copy of the marker is no proof")
	require.Len(t, *notes, 1)
	for _, bad := range []forge.CloseIssueSpec{{DuplicateOf: 7, Explanation: "x"}, {DuplicateOf: 2}, {DuplicateOf: 99, Explanation: "x"}} {
		require.Error(t, p.CloseIssue(context.Background(), repo1137, 7, bad))
	}
	for _, c := range f.calls {
		require.Equal(t, http.MethodGet, c.Method)
	}

	p, _, notes = closingFake(t, "opened", forged)
	require.NoError(t, p.CloseIssue(context.Background(), repo1137, 7, spec))
	require.Len(t, *notes, 2, "the reason was taken as posted from a stranger's comment")
}
