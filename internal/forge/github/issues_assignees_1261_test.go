package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1261: a task could not see who has an issue. The stub answers as
// GitHub documents assignee=none: assigned issues are left out.
func TestIssues1261_ShowAndFilterAssignees(t *testing.T) {
	const taken = `{"number":1,"state":"open","user":{"login":"ann"},"assignees":[{"login":"bob"},{"login":"cy"}]}`
	const free = `{"number":2,"state":"open","user":{"login":"ann"},"assignees":[]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := "[" + taken + "," + free + "]"
		switch {
		case r.URL.Path == "/repos/o/r/issues/1":
			body = taken
		case r.URL.Path == "/repos/o/r/issues/1/comments":
			body = "[]"
		case r.URL.Query().Get("assignee") == "none":
			body = "[" + free + "]"
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	p := testProvider(srv.URL)
	ctx := context.Background()

	all, err := p.ListIssues(ctx, "o/r", forge.IssueFilter{})
	if err != nil || len(all.Issues) != 2 || !reflect.DeepEqual(all.Issues[0].Assignees, []string{"bob", "cy"}) || all.Issues[1].Assignees == nil {
		t.Fatalf("list = %+v, %v; want the assignees, and an empty list for nobody", all.Issues, err)
	}
	open, err := p.ListIssues(ctx, "o/r", forge.IssueFilter{Unassigned: true})
	if err != nil || len(open.Issues) != 1 || open.Issues[0].Number != 2 {
		t.Fatalf("unassigned = %+v, %v; want issue 2 only", open.Issues, err)
	}
	one, err := p.GetIssue(ctx, "o/r", 1)
	if err != nil || !reflect.DeepEqual(one.Assignees, []string{"bob", "cy"}) {
		t.Fatalf("issue 1 = %+v, %v", one, err)
	}
}
