package gitlab

// GitHub #1174 (the whole-change audit of 2026.12.5) and #1161.

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"vornik.io/vornik/internal/forge"
)

// A proxy that strips X-Next-Page made a long merge request look whole after
// its first page.
func TestFetchDiff1174_ReadsOnWhenTheNextPageHeaderIsMissing(t *testing.T) {
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1/diffs": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Del("X-Next-Page")
			switch n := r.URL.Query().Get("page"); n {
			case "1", "2":
				_, _ = fmt.Fprintf(w, `[{"old_path":"f%s","new_path":"f%s","diff":"@@ -1 +1 @@\n-a\n+b\n"}]`, n, n)
			default:
				_, _ = w.Write([]byte(`[]`))
			}
		},
	})
	d, err := p.FetchDiff(context.Background(), "acme/team/app", 1)
	if err != nil || !strings.Contains(string(d), "b/f1") || !strings.Contains(string(d), "b/f2") {
		t.Fatalf("both pages must be read: %v\n%s", err, d)
	}
	if len(f.calls) != 3 {
		t.Errorf("%d calls, want 3 (the empty page ends the list)", len(f.calls))
	}
	// A front that also ignores the page number never ends the list; that is
	// refused, not reviewed in part.
	p, _ = newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1/diffs": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Del("X-Next-Page")
			_, _ = w.Write([]byte(`[{"old_path":"x","new_path":"x","diff":"@@ -1 +1 @@\n-a\n+b\n"}]`))
		},
	})
	if _, err := p.FetchDiff(context.Background(), "acme/team/app", 1); err == nil {
		t.Error("a list that never ends must be refused")
	}
}

// 401 on approve is "already approved" and also "token not accepted".
func TestPostReview1174_A401IsAnApprovalOnlyWhenItIsOnRecord(t *testing.T) {
	for name, c := range map[string]struct {
		approvals func(http.ResponseWriter, *http.Request)
		want      string // in the note; "" when it says nothing of the approval
	}{
		"already approved":       {answer(200, apiFixture(t, "approve_ok")), ""},
		"not approved":           {answer(200, apiFixture(t, "unapprove_ok")), "was not recorded"},
		"the token is not valid": {answer(401, []byte(`{"message":"401 Unauthorized"}`)), "may not be recorded"},
	} {
		p, f := newFake(t, reviewRoutes(t, map[string]func(http.ResponseWriter, *http.Request){
			"POST " + proj + "/merge_requests/1/approve":  answer(401, apiFixture(t, "approve_again")),
			"GET " + proj + "/merge_requests/1/approvals": c.approvals,
		}))
		if err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "Review.", Event: forge.ReviewApprove, CommitID: reviewHeadNew}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := noteOf(t, f); !strings.Contains(n, c.want) || (c.want == "" && strings.Contains(n, "recorded")) {
			t.Errorf("%s: note %q", name, n)
		}
	}
}

// An open merge request from the same branch into another one is not this one.
func TestOpenChangeRequest1174_MatchesTheTargetBranch(t *testing.T) {
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests":  answer(200, []byte(`[{"iid":1,"state":"opened","target_branch":"release","web_url":"https://gitlab.example.org/-/merge_requests/1"}]`)),
		"POST " + proj + "/merge_requests": answer(201, []byte(`{"iid":2,"state":"opened","web_url":"https://gitlab.example.org/-/merge_requests/2"}`)),
	})
	got, err := p.OpenChangeRequest(context.Background(), forge.ChangeRequestSpec{Repo: "acme/team/app", Head: "feat", Base: "main", Title: "x"})
	if err != nil || !strings.HasSuffix(got, "/merge_requests/2") {
		t.Fatalf("got %q %v", got, err)
	}
	if !strings.Contains(f.calls[0].Query, "target_branch=main") {
		t.Errorf("query %q", f.calls[0].Query)
	}
}

func TestHeadSHA1161(t *testing.T) {
	p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1": answer(200, []byte(`{"iid":1,"state":"opened","sha":"`+headSecond+`"}`)),
	})
	var r forge.HeadReader = p
	if got, err := r.HeadSHA(context.Background(), "acme/team/app", 1); err != nil || got != headSecond {
		t.Fatalf("got %q %v", got, err)
	}
	if _, err := r.HeadSHA(context.Background(), "acme/team/app", 2); err == nil {
		t.Error("a merge request that is not there must be an error")
	}
}
