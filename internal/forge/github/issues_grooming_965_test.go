package github

// GitHub #965 (github-app-channel design, "Phase 2b", round 9 requirements
// 2, 5 and 6's provider half): the grooming job's provider calls.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"vornik.io/vornik/internal/forge"
)

var _ forge.IssueGroomer = (*Provider)(nil)

func TestGrooming965_AddCommentPostsTheBody(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/o/r/issues/7/comments" {
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, 400)
			return
		}
		var v map[string]string
		_ = json.NewDecoder(r.Body).Decode(&v)
		got = v["body"]
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	if err := testProvider(srv.URL).AddComment(context.Background(), "o/r", 7, "status: waits on #1"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "status: waits on #1") {
		t.Fatalf("posted %q", got)
	}
	if err := testProvider(srv.URL).AddComment(context.Background(), "o/r", 7, "  "); err == nil {
		t.Fatal("an empty comment must be refused before the network")
	}
}

// A move adds `to`, then removes `from`; a label already gone (404) is done,
// so a repeated move is harmless; another error on the remove is reported.
func TestGrooming965_MoveLabelAddsThenRemoves(t *testing.T) {
	var calls []string
	removeStatus := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.EscapedPath())
		if r.Method == http.MethodDelete {
			w.WriteHeader(removeStatus)
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	p := testProvider(srv.URL)
	ctx := context.Background()
	if err := p.MoveLabel(ctx, "o/r", 3, "release:next", "release:current"); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /repos/o/r/issues/3/labels", "DELETE /repos/o/r/issues/3/labels/release:next"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %v, want %v", calls, want)
	}
	removeStatus = http.StatusNotFound
	if err := p.MoveLabel(ctx, "o/r", 3, "release:next", "release:current"); err != nil {
		t.Fatalf("a label already gone is done: %v", err)
	}
	removeStatus = http.StatusInternalServerError
	if err := p.MoveLabel(ctx, "o/r", 3, "release:next", "release:current"); err == nil {
		t.Fatal("a failed remove must be reported (the issue then carries both labels)")
	}
}

// Requirement 2: a move holds issueMu across its add and remove, as
// CloseIssue does across its read, comment and close.
func TestGrooming965_MoveLabelHoldsTheIssueLock(t *testing.T) {
	p := testProvider("http://127.0.0.1:1")
	p.issueMu.Lock()
	done := make(chan struct{})
	go func() {
		_ = p.MoveLabel(context.Background(), "o/r", 3, "release:next", "release:current")
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("MoveLabel ran while issueMu was held")
	default:
	}
	p.issueMu.Unlock()
	<-done
}

func TestGrooming965_CompareCommitReadsDefaultCompareAndMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		case "/repos/o/r/compare/main...abc1234":
			_, _ = w.Write([]byte(`{"status":"behind"}`))
		case "/repos/o/r/commits/abc1234":
			_, _ = w.Write([]byte(`{"sha":"abc1234","commit":{"message":"fix: #12 the thing"}}`))
		default:
			http.Error(w, r.URL.Path, 404)
		}
	}))
	defer srv.Close()
	ev, err := testProvider(srv.URL).CompareCommit(context.Background(), "o/r", "abc1234")
	if err != nil {
		t.Fatal(err)
	}
	if ev.DefaultBranch != "main" || ev.Status != "behind" || ev.Message != "fix: #12 the thing" || !ev.OnDefaultBranch() {
		t.Fatalf("evidence %+v", ev)
	}
	if !ev.Cites(12) || ev.Cites(1) || ev.Cites(123) {
		t.Fatal("Cites must match #N as a whole number")
	}
	if _, err := testProvider(srv.URL).CompareCommit(context.Background(), "o/r", "not a sha!"); err == nil {
		t.Fatal("a malformed sha must be refused before the network")
	}
	for _, st := range []string{"ahead", "diverged"} {
		if (forge.CommitEvidence{Status: st}).OnDefaultBranch() {
			t.Fatalf("status %q is not on the default branch", st)
		}
	}
}

// CloseIssueWithEvidence posts its evidence comment once (its own marker),
// then closes with the reason's state_reason; a repeat is harmless.
func TestGrooming965_CloseIssueWithEvidence(t *testing.T) {
	var mu sync.Mutex
	var comments []map[string]any
	state, reason := "open", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/comments") && r.Method == http.MethodPost:
			var v map[string]any
			_ = json.NewDecoder(r.Body).Decode(&v)
			v["performed_via_github_app"] = map[string]int{"id": 1}
			comments = append(comments, v)
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode(comments)
		case r.Method == http.MethodPatch:
			var v map[string]string
			_ = json.NewDecoder(r.Body).Decode(&v)
			state, reason = v["state"], v["state_reason"]
			_, _ = w.Write([]byte(`{}`))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 5, "state": state, "comments": len(comments)})
		}
	}))
	defer srv.Close()
	p := testProvider(srv.URL)
	spec := forge.EvidenceClose{Reason: forge.CloseCompleted, Comment: "Shipped in abc123.", Key: "batch-1"}
	for i := 0; i < 2; i++ {
		if err := p.CloseIssueWithEvidence(context.Background(), "o/r", 5, spec); err != nil {
			t.Fatal(err)
		}
	}
	if len(comments) != 1 || state != "closed" || reason != "completed" {
		t.Fatalf("comments=%d state=%s reason=%s", len(comments), state, reason)
	}
	body, _ := comments[0]["body"].(string)
	if !strings.Contains(body, "Shipped in abc123.") || !strings.Contains(body, "vornik-grooming-close:") {
		t.Fatalf("comment %q", body)
	}
	if err := p.CloseIssueWithEvidence(context.Background(), "o/r", 5, forge.EvidenceClose{Reason: "wontfix", Comment: "x", Key: "k"}); err == nil {
		t.Fatal("a reason other than completed or not_planned must be refused")
	}
}

// Review fc95 F1: the shared close helper must keep the duplicate path's
// error texts exactly; a caller matching "duplicate marker" kept working.
func TestGrooming965_DuplicateCloseKeepsItsErrorTexts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := 1
		if strings.HasSuffix(r.URL.Path, "/2") {
			n = 2
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": "open", "comments": forge.MaxIssueComments + 1})
	}))
	defer srv.Close()
	err := testProvider(srv.URL).CloseIssue(context.Background(), "o/r", 1, forge.CloseIssueSpec{DuplicateOf: 2, Explanation: "same"})
	if err == nil || err.Error() != "forge: cannot verify duplicate marker beyond comment cap" {
		t.Fatalf("got %v", err)
	}
}
