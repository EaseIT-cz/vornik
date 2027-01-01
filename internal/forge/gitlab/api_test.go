package gitlab

// GitHub #1133 (forge-provider-design.md §10.2): every endpoint against an
// httptest server answering with responses recorded from GitLab CE 19.7.0
// (testdata/api).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/spawn"
)

func init() {
	// The push runs as the spawn law's GitWorkspace kind; these tests push
	// from t.TempDir() clones.
	if err := spawn.RegisterWorkspaceRoot(os.TempDir()); err != nil {
		panic(err)
	}
	forge.SetWriteSpacing(0)
}

func apiFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/api/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type seen struct {
	Method, RawPath, Query, Token, Body string
}

// fakeGitLab serves routes keyed by "METHOD escaped-path" and records every
// request.
type fakeGitLab struct {
	mu     sync.Mutex
	calls  []seen
	routes map[string]func(w http.ResponseWriter, r *http.Request)
}

func newFake(t *testing.T, routes map[string]func(w http.ResponseWriter, r *http.Request)) (*Provider, *fakeGitLab) {
	t.Helper()
	f := &fakeGitLab{routes: routes}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b)) // the route may read it too
		f.mu.Lock()
		f.calls = append(f.calls, seen{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("PRIVATE-TOKEN"), string(b)})
		f.mu.Unlock()
		h, ok := f.routes[r.Method+" "+r.URL.EscapedPath()]
		if !ok {
			http.Error(w, `{"message":"404 Not Found"}`, http.StatusNotFound)
			return
		}
		// GitLab sends the header on every list, empty on the last page.
		w.Header().Set("X-Next-Page", "")
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	p := testProvider(t)
	// The guarded client refuses loopback; the fake is on loopback, so the
	// test uses the server's own client (the guard is tested below).
	p.httpClient = srv.Client()
	p.apiBase = srv.URL + "/api/v4"
	p.token = func() string { return "glpat-test" }
	return p, f
}

func answer(status int, body []byte, hdr ...string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		for i := 0; i+1 < len(hdr); i += 2 {
			w.Header().Set(hdr[i], hdr[i+1])
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
}

const proj = "/api/v4/projects/acme%2Fteam%2Fapp"

func TestFetchDiff_1133(t *testing.T) {
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1/diffs": answer(200, apiFixture(t, "mr_diffs")),
	})
	d, err := p.FetchDiff(context.Background(), "acme/team/app", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"diff --git a/a.txt b/a.txt\n", "diff --git a/b.txt b/b.txt\nnew file mode 100644\n--- /dev/null\n+++ b/b.txt\n", "+three\n"} {
		if !strings.Contains(string(d), want) {
			t.Errorf("diff lacks %q:\n%s", want, d)
		}
	}
	if c := f.calls[0]; c.Token != "glpat-test" || !strings.Contains(c.Query, "per_page=100") {
		t.Errorf("request: %+v", c)
	}
}

func TestFetchDiff_PagesAndRefusesACutFile_1133(t *testing.T) {
	page := 0
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1/diffs": func(w http.ResponseWriter, r *http.Request) {
			page++
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("X-Next-Page", "2")
				_, _ = w.Write([]byte(`[{"old_path":"x","new_path":"x","diff":"@@ -1 +1 @@\n-a\n+b\n"}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"old_path":"y","new_path":"y","diff":"@@ -1 +1 @@\n-c\n+d\n"}]`))
		},
	})
	d, err := p.FetchDiff(context.Background(), "acme/team/app", 1)
	if err != nil || !strings.Contains(string(d), "a/x b/x") || !strings.Contains(string(d), "a/y b/y") || len(f.calls) != 2 {
		t.Fatalf("two pages: %v, %d calls\n%s", err, len(f.calls), d)
	}
	p, _ = newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1/diffs": answer(200, []byte(`[{"old_path":"big","new_path":"big","too_large":true,"diff":""}]`)),
	})
	if _, err := p.FetchDiff(context.Background(), "acme/team/app", 1); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("a file GitLab cut must fail the fetch, got %v", err)
	}
}

func TestCompareDiff_ChecksAncestry_1133(t *testing.T) {
	const base, head = headFirst, headSecond
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/repository/merge_base": answer(200, apiFixture(t, "merge_base")),
		"GET " + proj + "/repository/compare":    answer(200, apiFixture(t, "compare")),
	})
	d, err := p.CompareDiff(context.Background(), "acme/team/app", base, head)
	if err != nil || !strings.Contains(string(d), "+TWO\n") {
		t.Fatalf("compare: %v\n%s", err, d)
	}
	if q := f.calls[0].Query; !strings.Contains(q, base) || !strings.Contains(q, head) {
		t.Errorf("merge_base query %q", q)
	}
	// After a force-push the recorded base is no ancestor: the contract
	// says error, so the caller reviews everything.
	p, f = newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/repository/merge_base": answer(200, []byte(`{"id":"cbaccce8578db1bdc6fa45bf6af36d32bab20e29"}`)),
		"GET " + proj + "/repository/compare":    answer(200, apiFixture(t, "compare")),
	})
	if _, err := p.CompareDiff(context.Background(), "acme/team/app", base, head); err == nil || !strings.Contains(err.Error(), "not an ancestor") {
		t.Fatalf("a base that is not the merge base must error, got %v", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("compare must not be called after the ancestry check fails: %d calls", len(f.calls))
	}
	p, _ = newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/repository/merge_base": answer(200, apiFixture(t, "merge_base")),
		"GET " + proj + "/repository/compare":    answer(200, []byte(`{"compare_timeout":true,"diffs":[]}`)),
	})
	if _, err := p.CompareDiff(context.Background(), "acme/team/app", base, head); err == nil {
		t.Fatal("a compare GitLab timed out on must error")
	}
}

func TestOpenChangeRequest_1133(t *testing.T) {
	// An open merge request for the branch is returned, not duplicated.
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests": answer(200, apiFixture(t, "mr_list_by_branch")),
	})
	got, err := p.OpenChangeRequest(context.Background(), forge.ChangeRequestSpec{Repo: "acme/team/app", Head: "feat", Base: "main", Title: "x"})
	if err != nil || !strings.HasSuffix(got, "/acme/team/app/-/merge_requests/1") || len(f.calls) != 1 {
		t.Fatalf("idempotent open: %q %v (%d calls)", got, err, len(f.calls))
	}
	p, f = newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests":  answer(200, []byte(`[]`)),
		"POST " + proj + "/merge_requests": answer(201, []byte(`{"iid":2,"state":"opened","web_url":"https://gitlab.example.org/acme/team/app/-/merge_requests/2"}`)),
	})
	got, err = p.OpenChangeRequest(context.Background(), forge.ChangeRequestSpec{Repo: "acme/team/app", Head: "fix/issue-1", Base: "main", Title: "Fix a", Body: "Closes #1", Labels: []string{"vornik", "bot"}, Draft: true})
	if err != nil || !strings.HasSuffix(got, "/merge_requests/2") {
		t.Fatalf("open: %q %v", got, err)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(f.calls[1].Body), &sent)
	if sent["title"] != "Draft: Fix a" || sent["source_branch"] != "fix/issue-1" || sent["target_branch"] != "main" || sent["labels"] != "vornik,bot" || sent["description"] != "Closes #1" {
		t.Errorf("sent %v", sent)
	}
}

func TestPostCommentAndReview_1133(t *testing.T) {
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST " + proj + "/merge_requests/1/notes": answer(201, []byte(`{"id":9}`)),
	})
	if err := p.PostReview(context.Background(), "acme/team/app", 1, forge.ReviewSpec{Body: "Looks good.", Event: forge.ReviewEvent("APPROVE"),
		Comments: []forge.ReviewLineComment{{Path: "a.txt", Line: 2, Body: "typo"}}}); err != nil {
		t.Fatal(err)
	}
	// No diff version is served, so the finding is listed in the note
	// (#1134 places it as a discussion when a version is found).
	if n := noteOf(t, f); !strings.HasPrefix(n, "Looks good.") || !strings.Contains(n, "`a.txt:2`: typo") {
		t.Errorf("review note %q", n)
	}
	p, _ = newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST " + proj + "/merge_requests/1/notes": answer(403, []byte(`{"message":"403 Forbidden"}`)),
	})
	if err := p.PostComment(context.Background(), "acme/team/app", 1, "x"); err == nil {
		t.Fatal("a refused note must error")
	}
}

func TestVerifyPushAccess_1133(t *testing.T) {
	for name, c := range map[string]struct {
		status  int
		body    []byte
		wantErr string
	}{
		"project token with both scopes":  {200, apiFixture(t, "bot_pat_self"), ""},
		"a missing scope":                 {200, []byte(`{"active":true,"revoked":false,"scopes":["read_api"]}`), "api, write_repository"},
		"revoked":                         {200, []byte(`{"active":false,"revoked":true,"scopes":["api","write_repository"]}`), "revoked"},
		"scopes unknown on this instance": {404, []byte(`{"message":"404 Not Found"}`), ""},
		"bad token":                       {401, []byte(`{"message":"401 Unauthorized"}`), "401"},
	} {
		p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
			"GET /api/v4/personal_access_tokens/self": answer(c.status, c.body),
		})
		err := p.VerifyPushAccess(context.Background())
		if (c.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: err %v, want %q", name, err, c.wantErr)
		}
	}
}

func TestNoTokenSendsNothing_1133(t *testing.T) {
	p, f := newFake(t, nil)
	p.token = func() string { return "" }
	if _, err := p.FetchDiff(context.Background(), "acme/team/app", 1); !errors.Is(err, errNoToken) {
		t.Fatalf("err %v, want errNoToken", err)
	}
	if err := p.PushBranch(context.Background(), t.TempDir(), "acme/team/app", "b", "s"); !errors.Is(err, errNoToken) {
		t.Fatalf("push err %v, want errNoToken", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("%d requests went out with no token", len(f.calls))
	}
}

// A 429 with GitLab's RateLimit-Reset holds the credential's gate, so the
// next call is refused without a request.
func TestRateLimitHoldsTheGate_1133(t *testing.T) {
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + proj + "/merge_requests/1/diffs": answer(429, []byte(`{"message":"Retry later"}`), "Retry-After", "60"),
	})
	p.tokenEnv = "GITLAB_TOKEN_RATE_TEST" // its own gate
	if _, err := p.FetchDiff(context.Background(), "acme/team/app", 1); err == nil {
		t.Fatal("a 429 must error")
	}
	if _, err := p.FetchDiff(context.Background(), "acme/team/app", 1); err == nil || !strings.Contains(err.Error(), "rate-limited") {
		t.Fatalf("the held gate must refuse the next call, got %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("%d requests went out, want 1", len(f.calls))
	}
}

// The real client dials through dialguard: loopback is never reachable,
// with or without allowed_cidrs (which grants private ranges only).
func TestGuardedClientRefusesLoopback_1133(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"scopes":["api","write_repository"]}`))
	}))
	defer srv.Close()
	for _, cidrs := range [][]string{nil, {"10.0.0.0/8"}} {
		p, err := New(forge.Config{Provider: forge.ProviderGitLab, GitLab: forge.GitLabConfig{BaseURL: srv.URL, AllowedCIDRs: cidrs}})
		if err != nil {
			t.Fatal(err)
		}
		p.token = func() string { return "glpat-test" }
		if err := p.VerifyPushAccess(context.Background()); err == nil {
			t.Fatalf("allowed_cidrs %v: the guarded client reached a loopback server", cidrs)
		}
	}
}

func TestProjectPathEscapesNestedGroups_1133(t *testing.T) {
	if got := projectPath("acme/team/app"); got != "/projects/acme%2Fteam%2Fapp" {
		t.Fatalf("projectPath = %q", got)
	}
}

// The client keeps the private-ranges-only rule itself, not only through
// project validation (code review 5aa0, finding 3): a config built without
// the registry cannot pin a public or loopback range.
func TestNewRefusesNonPrivatePins_1133(t *testing.T) {
	for _, c := range []string{"8.8.8.0/24", "127.0.0.0/8", "169.254.0.0/16"} {
		if _, err := New(forge.Config{Provider: forge.ProviderGitLab, GitLab: forge.GitLabConfig{AllowedCIDRs: []string{c}}}); err == nil {
			t.Errorf("allowed_cidrs %s must be refused", c)
		}
	}
}
