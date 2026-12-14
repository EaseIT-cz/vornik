package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"vornik.io/vornik/internal/forge"
)

// GitHub #1046: grooming lists the issues untouched longest first, so the
// listing passes sort and direction through to GitHub; without them the
// query carries neither (GitHub's default, newest created first).
func TestListIssues_SortAndDirection_1046(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Query().Get("sort")+"/"+r.URL.Query().Get("direction"))
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	p := testProvider(srv.URL)
	if _, err := p.ListIssues(context.Background(), "o/r", forge.IssueFilter{Sort: "updated", Direction: "asc"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ListIssues(context.Background(), "o/r", forge.IssueFilter{}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "updated/asc" || got[1] != "/" {
		t.Fatalf("queries %v, want updated/asc then neither", got)
	}
	if _, err := p.ListIssues(context.Background(), "o/r", forge.IssueFilter{Sort: "title"}); err == nil {
		t.Fatal("an unknown sort must be refused")
	}
	if _, err := p.ListIssues(context.Background(), "o/r", forge.IssueFilter{Direction: "up"}); err == nil {
		t.Fatal("an unknown direction must be refused")
	}
}
