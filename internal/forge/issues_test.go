package forge

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIssueValidationAndClipping(t *testing.T) {
	for _, repo := range []string{"a/b", "A/r.git", "one-owner/repo_name"} {
		if err := ValidateIssueRepo(repo); err != nil {
			t.Fatal(repo, err)
		}
	}
	for _, repo := range []string{"", "a/b/c", "a/..", "../b", "a/%2e", "a/" + strings.Repeat("b", 256)} {
		if ValidateIssueRepo(repo) == nil {
			t.Fatal(repo)
		}
	}
	for _, labels := range [][]string{{""}, {"a\n"}, {strings.Repeat("a", 101)}, {string([]byte{255})}, make([]string, 101)} {
		if ValidateIssueLabels(labels) == nil {
			t.Fatal(labels)
		}
	}
	if ValidateIssueLabels([]string{"bug", "priority: high"}) != nil {
		t.Fatal("valid labels")
	}
	f, err := (IssueFilter{}).Resolve()
	if err != nil || f.Page != 1 || f.PerPage != 30 || f.State != "open" {
		t.Fatal(f, err)
	}
	for _, f := range []IssueFilter{{Page: MaxIssuePages + 1}, {Page: -1}, {PerPage: 101}, {PerPage: -1}, {State: "bad"}, {Since: "bad"}, {Labels: []string{""}}} {
		if _, err := f.Resolve(); err == nil {
			t.Fatal(f)
		}
	}
	for _, state := range []string{"closed", "all"} {
		if _, err := (IssueFilter{State: state, Since: "2026-10-11T00:00:00Z"}).Resolve(); err != nil {
			t.Fatal(err)
		}
	}
	if v, trunc := ClipIssueText("short"); v != "short" || trunc {
		t.Fatal(v, trunc)
	}
	if v, trunc := ClipIssueText(strings.Repeat("€", 10000)); !trunc || !utf8.ValidString(v) || len(v) > MaxIssueTextBytes {
		t.Fatal(len(v), trunc)
	}
}

// GitHub #982 2.3.0: a listing can ask for short bodies, so a 30-issue page
// stays inside the agent's context cap (production pages reached 115 KB).
func TestIssueFilterBodyChars982(t *testing.T) {
	for _, n := range []int{0, 1, 400, MaxIssueTextBytes} {
		if _, err := (IssueFilter{BodyChars: n}).Resolve(); err != nil {
			t.Fatalf("body_chars %d refused: %v", n, err)
		}
	}
	for _, n := range []int{-1, MaxIssueTextBytes + 1} {
		if _, err := (IssueFilter{BodyChars: n}).Resolve(); err == nil {
			t.Fatalf("body_chars %d accepted", n)
		}
	}
	list := IssueList{Issues: []Issue{{Number: 1, Body: "héllo world"}, {Number: 2, Body: "ok"}}}
	got := ClipListBodies(list, 2)
	if got.Issues[0].Body != "h" || !got.Issues[0].Truncated || !got.Truncated {
		t.Fatalf("a body longer than body_chars was not clipped on a rune boundary and marked: %+v", got.Issues[0])
	}
	if got.Issues[1].Body != "ok" || got.Issues[1].Truncated {
		t.Fatalf("a short body changed: %+v", got.Issues[1])
	}
	// Exactly n bytes is not clipped; a body the provider already clipped
	// keeps its flag.
	exact := ClipListBodies(IssueList{Issues: []Issue{{Body: "abcde"}, {Body: "x", Truncated: true}}}, 5)
	if exact.Issues[0].Truncated || exact.Issues[0].Body != "abcde" || !exact.Issues[1].Truncated {
		t.Fatalf("boundary cases: %+v", exact.Issues)
	}
	if same := ClipListBodies(list, 0); same.Issues[0].Body != "héllo world" {
		t.Fatal("body_chars 0 must keep the body")
	}
}

func TestValidateRepoPath_1133(t *testing.T) {
	for _, ok := range []string{"acme/app", "acme/team/app", "a/b/c/d"} {
		if err := ValidateRepoPath(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"app", "acme/", "/app", "acme//app", "acme/app?x=1", "acme/../app", "acme/a b"} {
		if ValidateRepoPath(bad) == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}
