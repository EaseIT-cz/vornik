package api

// GitHub #965 (github-app-channel design, "Phase 2b", slice 3): the gate's
// grooming writes. Each is bounded daemon-side, never by a prompt.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

type groomTestProvider struct {
	*issueTestProvider
	comments []string
	moves    [][2]string
	evidence forge.CommitEvidence
	evErr    error
	evCalls  int
	// failComment makes AddComment fail, as a timed-out call would.
	failComment bool
}

func (p *groomTestProvider) AddComment(_ context.Context, _ string, _ int, body string) error {
	if p.failComment {
		return errors.New("context deadline exceeded")
	}
	p.writes++
	p.comments = append(p.comments, body)
	return nil
}
func (p *groomTestProvider) MoveLabel(_ context.Context, _ string, _ int, from, to string) error {
	p.writes++
	p.moves = append(p.moves, [2]string{from, to})
	return nil
}
func (p *groomTestProvider) CompareCommit(context.Context, string, string) (forge.CommitEvidence, error) {
	p.evCalls++
	return p.evidence, p.evErr
}
func (p *groomTestProvider) CloseIssueWithEvidence(context.Context, string, int, forge.EvidenceClose) error {
	p.writes++
	return nil
}

type groomTestResolver struct{ p *groomTestProvider }

func (r groomTestResolver) ForgeProvider(context.Context, string) (forge.ForgeProvider, error) {
	return r.p, nil
}

// groomServer is issueServer with the grooming keys on and a provider that
// implements forge.IssueGroomer. Issue 1 is cited by the default evidence.
func groomServer(t *testing.T) (*Server, *groomTestProvider, *stubAuditRepo) {
	t.Helper()
	s, base, audit := issueServer(t)
	p := &groomTestProvider{issueTestProvider: base,
		evidence: forge.CommitEvidence{DefaultBranch: "main", Status: "behind", Message: "fix: #1 the bug"}}
	s.forgeIssueResolver = groomTestResolver{p}
	iss := &s.projectRegistry.GetProject("p").Forge.Issues
	iss.AllowedLabels = []string{"bug", "release:current", "release:next"}
	iss.RemovableLabels = []string{"release:current", "release:next"}
	iss.EvidenceLabels = []string{"release:current"}
	iss.CommentsEnabled, iss.MaxCommentsPerRun = true, 2
	iss.MaxLabelWritesPerRun = 3
	s.agentRoleAllowlistForTest = func(context.Context, string) (agenttools.Allowlist, mcpGapReason) {
		return agenttools.Allowlist{Role: []string{"forge_list_issues", "forge_get_issue", "forge_list_labels", "forge_add_labels", "forge_set_labels",
			"forge_close_issue", "forge_add_comment", "forge_move_label"}}, mcpGapNone
	}
	return s, p, audit
}

func TestGroomGate965_CommentIsMarkedEscapedAndDisclosed(t *testing.T) {
	s, p, _ := groomServer(t)
	resp := decodeQueryResp(t, issueCall(s, `{"operation":"add_comment","repo":"o/r","number":1,"body":"Shipped in abc1234; ping @someone."}`))
	if resp.Refusal != "" || len(p.comments) != 1 {
		t.Fatalf("refusal %q, comments %d", resp.Refusal, len(p.comments))
	}
	body := p.comments[0]
	if !strings.HasPrefix(body, "Vornik weekly grooming, "+time.Now().UTC().Format("2006-01-02")+":") {
		t.Errorf("the daemon's marker line must lead the comment: %q", body)
	}
	if strings.Contains(body, "@someone") {
		t.Errorf("an @ mention must be escaped so the comment notifies no one: %q", body)
	}
	if !strings.Contains(body, publicationNoticeText()) {
		t.Errorf("the comment must carry the Art 50 notice (round 9 requirement 3): %q", body)
	}
}

func TestGroomGate965_CommentRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		mut              func(*Server)
	}{
		{"comments off", `{"operation":"add_comment","repo":"o/r","number":1,"body":"x"}`, "comments", func(s *Server) {
			s.projectRegistry.GetProject("p").Forge.Issues.CommentsEnabled = false
		}},
		{"empty body", `{"operation":"add_comment","repo":"o/r","number":1,"body":"  "}`, "comment", nil},
		{"oversize body", `{"operation":"add_comment","repo":"o/r","number":1,"body":"` + strings.Repeat("a", forge.MaxIssueTextBytes+1) + `"}`, "comment", nil},
		{"unsafe body", `{"operation":"add_comment","repo":"o/r","number":1,"body":"AKIAIOSFODNN7EXAMPLE"}`, "safety", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p, _ := groomServer(t)
			if tc.mut != nil {
				tc.mut(s)
			}
			resp := decodeQueryResp(t, issueCall(s, tc.body))
			if !strings.Contains(strings.ToLower(resp.Refusal), tc.want) || p.writes != 0 {
				t.Fatalf("refusal %q (want %q), writes %d", resp.Refusal, tc.want, p.writes)
			}
		})
	}
}

func TestGroomGate965_MoveChecksBeforeItChanges(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"from not removable", `{"operation":"move_label","repo":"o/r","number":1,"from":"bug","to":"release:next"}`, "removable"},
		{"to not allowed", `{"operation":"move_label","repo":"o/r","number":1,"from":"release:next","to":"P1"}`, "allow"},
		{"same label", `{"operation":"move_label","repo":"o/r","number":1,"from":"release:next","to":"release:next"}`, "move"},
		{"evidence label without a sha", `{"operation":"move_label","repo":"o/r","number":1,"from":"release:next","to":"release:current"}`, "sha"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, p, _ := groomServer(t)
			resp := decodeQueryResp(t, issueCall(s, tc.body))
			if !strings.Contains(strings.ToLower(resp.Refusal), tc.want) || p.writes != 0 {
				t.Fatalf("refusal %q (want %q), writes %d", resp.Refusal, tc.want, p.writes)
			}
		})
	}
	s, p, _ := groomServer(t)
	resp := decodeQueryResp(t, issueCall(s, `{"operation":"move_label","repo":"o/r","number":1,"from":"release:current","to":"release:next"}`))
	if resp.Refusal != "" || len(p.moves) != 1 || p.moves[0] != [2]string{"release:current", "release:next"} {
		t.Fatalf("a move out needs no evidence: refusal %q, moves %v", resp.Refusal, p.moves)
	}
}

// The daemon checks the evidence for an evidence label whatever tool adds it:
// add_labels, set_labels or move_label.
func TestGroomGate965_EvidenceLabelNeedsACitingDefaultBranchCommit(t *testing.T) {
	adds := []string{
		`{"operation":"add_labels","repo":"o/r","number":1,"labels":["release:current"]%s}`,
		`{"operation":"set_labels","repo":"o/r","number":1,"labels":["release:current"]%s}`,
		`{"operation":"move_label","repo":"o/r","number":1,"from":"release:next","to":"release:current"%s}`,
	}
	for _, add := range adds {
		for _, tc := range []struct {
			name, sha, want string
			ev              forge.CommitEvidence
		}{
			{"no sha", ``, "sha", forge.CommitEvidence{}},
			{"not on the default branch", `,"sha":"abc1234"`, "default branch", forge.CommitEvidence{DefaultBranch: "main", Status: "ahead", Message: "fix: #1"}},
			{"does not cite the issue", `,"sha":"abc1234"`, "cite", forge.CommitEvidence{DefaultBranch: "main", Status: "behind", Message: "fix: #12"}},
		} {
			s, p, _ := groomServer(t)
			p.evidence = tc.ev
			body := strings.Replace(add, "%s", tc.sha, 1)
			resp := decodeQueryResp(t, issueCall(s, body))
			if !strings.Contains(strings.ToLower(resp.Refusal), tc.want) || p.writes != 0 {
				t.Fatalf("%s / %s: refusal %q (want %q), writes %d", body, tc.name, resp.Refusal, tc.want, p.writes)
			}
		}
		s, p, _ := groomServer(t)
		body := strings.Replace(add, "%s", `,"sha":"abc1234"`, 1)
		if resp := decodeQueryResp(t, issueCall(s, body)); resp.Refusal != "" || p.writes != 1 || p.evCalls != 1 {
			t.Fatalf("%s with good evidence: refusal %q, writes %d, evidence reads %d", body, resp.Refusal, p.writes, p.evCalls)
		}
	}
}

func TestGroomGate965_PerRunCaps(t *testing.T) {
	s, p, _ := groomServer(t)
	for i := 0; i < 2; i++ {
		if resp := decodeQueryResp(t, issueCall(s, `{"operation":"add_comment","repo":"o/r","number":1,"body":"note"}`)); resp.Refusal != "" {
			t.Fatalf("comment %d: %q", i, resp.Refusal)
		}
	}
	resp := decodeQueryResp(t, issueCall(s, `{"operation":"add_comment","repo":"o/r","number":1,"body":"note"}`))
	if !strings.Contains(resp.Refusal, "max_comments_per_run") || len(p.comments) != 2 {
		t.Fatalf("the third comment must be refused at the cap of 2: refusal %q, comments %d", resp.Refusal, len(p.comments))
	}
	for i := 0; i < 3; i++ {
		if resp := decodeQueryResp(t, issueCall(s, `{"operation":"add_labels","repo":"o/r","number":1,"labels":["bug"]}`)); resp.Refusal != "" {
			t.Fatalf("label write %d: %q", i, resp.Refusal)
		}
	}
	resp = decodeQueryResp(t, issueCall(s, `{"operation":"move_label","repo":"o/r","number":1,"from":"release:current","to":"release:next"}`))
	if !strings.Contains(resp.Refusal, "max_label_writes_per_run") {
		t.Fatalf("a move counts as a label write; the fourth must be refused at the cap of 3: %q", resp.Refusal)
	}
}

func TestGroomGate965_DryRunWritesNothingAndCountsTowardCaps(t *testing.T) {
	s, p, audit := groomServer(t)
	s.projectRegistry.GetProject("p").Forge.Issues.DryRun = true
	for _, body := range []string{
		`{"operation":"add_comment","repo":"o/r","number":1,"body":"note"}`,
		`{"operation":"add_labels","repo":"o/r","number":1,"labels":["bug"]}`,
		`{"operation":"move_label","repo":"o/r","number":1,"from":"release:current","to":"release:next"}`,
	} {
		w := issueCall(s, body)
		resp := decodeQueryResp(t, w)
		if resp.Refusal != "" || !strings.Contains(w.Body.String(), "dry_run") {
			t.Fatalf("%s: refusal %q, body %s", body, resp.Refusal, w.Body.String())
		}
	}
	if p.writes != 0 {
		t.Fatalf("dry_run wrote %d times", p.writes)
	}
	dry := 0
	for _, e := range audit.entries {
		if strings.Contains(e.ToolOutput, `"dry_run"`) {
			dry++
		}
	}
	if dry != 3 {
		t.Fatalf("each dry-run write is audited as dry_run; got %d", dry)
	}
	issueCall(s, `{"operation":"add_comment","repo":"o/r","number":1,"body":"note"}`)
	if resp := decodeQueryResp(t, issueCall(s, `{"operation":"add_comment","repo":"o/r","number":1,"body":"note"}`)); !strings.Contains(resp.Refusal, "max_comments_per_run") {
		t.Fatalf("dry-run comments count toward the cap, so a dry run shows where it would stop: %q", resp.Refusal)
	}
}

// A comment posts agent-written text publicly, as a close does, and a task's
// reads can span private repositories (audit 2026-10-12, finding C). A task
// that has read another repo through the forge tools may not comment here.
func TestGroomGate965_CommentRefusedAfterCrossRepoRead(t *testing.T) {
	s, p, _ := groomServer(t)
	s.projectRegistry.GetProject("p").GitHubApp.RepoAllowlist = []string{"o/private"}
	if resp := decodeQueryResp(t, issueCall(s, `{"operation":"get_issue","repo":"o/private","number":7}`)); resp.Refusal != "" {
		t.Fatal(resp)
	}
	resp := decodeQueryResp(t, issueCall(s, `{"operation":"add_comment","repo":"o/r","number":1,"body":"note"}`))
	if !strings.Contains(resp.Refusal, "another repo") || len(p.comments) != 0 {
		t.Fatalf("refusal %q, comments %d", resp.Refusal, len(p.comments))
	}
}

// Review 0573 F2/F3: the per-run cap fails closed. A row it cannot decode
// (injectable through the tool-audit route) refuses rather than undercount,
// as the cross-repo check does; a history that does not fit one page
// refuses; an applied_unencoded row counts like an ok one.
func TestGroomGate965_CapFailsClosed(t *testing.T) {
	// Label writes take no cross-repo check, so these reach the cap code.
	labelCall := `{"operation":"add_labels","repo":"o/r","number":1,"labels":["bug"]}`
	// The daemon's own rows, as it writes them ({"operation":...}); the cap
	// check counts only these (#985), and an undecodable one still refuses.
	row := func(out string) *persistence.ToolAuditEntry {
		return &persistence.ToolAuditEntry{TaskID: "t1", ToolName: "forge_add_labels", ToolInput: `{"operation":"add_labels","repo":"o/r"}`, ToolOutput: out}
	}
	t.Run("undecodable row", func(t *testing.T) {
		s, p, audit := groomServer(t)
		audit.entries = append(audit.entries, row("not json"))
		resp := decodeQueryResp(t, issueCall(s, labelCall))
		if !strings.Contains(resp.Refusal, "fail closed") || p.writes != 0 {
			t.Fatalf("refusal %q, writes %d", resp.Refusal, p.writes)
		}
	})
	t.Run("history past one page", func(t *testing.T) {
		s, p, audit := groomServer(t)
		for i := 0; i < 3*registry.MaxGroomingCap+16; i++ {
			audit.entries = append(audit.entries, row(`{"status":"pending"}`))
		}
		resp := decodeQueryResp(t, issueCall(s, labelCall))
		if resp.Refusal == "" || p.writes != 0 {
			t.Fatalf("a history past one page must refuse: refusal %q, writes %d", resp.Refusal, p.writes)
		}
	})
	t.Run("applied_unencoded counts", func(t *testing.T) {
		s, p, audit := groomServer(t)
		for i := 0; i < 3; i++ {
			audit.entries = append(audit.entries, row(`{"status":"`+forgeIssueStatusAppliedUnencoded+`"}`))
		}
		resp := decodeQueryResp(t, issueCall(s, labelCall))
		if !strings.Contains(resp.Refusal, "max_label_writes_per_run") || p.writes != 0 {
			t.Fatalf("three applied_unencoded rows reach the cap of 3: refusal %q, writes %d", resp.Refusal, p.writes)
		}
	})
}

// Review 0573 F1: a grooming write whose outcome is unknown (the provider
// errored) is counted, so the metric shows it without a report.
func TestGroomGate965_ErroredWriteIsCounted(t *testing.T) {
	s, p, _ := groomServer(t)
	p.failComment = true
	before := testutil.ToFloat64(forgeGroomingWrites.WithLabelValues("p", "error"))
	issueCall(s, `{"operation":"add_comment","repo":"o/r","number":1,"body":"note"}`)
	if got := testutil.ToFloat64(forgeGroomingWrites.WithLabelValues("p", "error")) - before; got != 1 {
		t.Fatalf("errored grooming writes counted %v, want 1", got)
	}
}
