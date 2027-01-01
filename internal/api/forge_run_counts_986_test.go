package api

// GitHub #986 (github-app-channel design, amendment "the report's write
// counts come from the daemon"): found at production, the issue-triage 2.3.2
// acceptance dry run (task_20261202095733_37f4df2bf2ed80de) reported 31
// label writes where the daemon's audit logged 50. forge_run_counts returns
// the calling task's own daemon rows of the write tools for one repository,
// by operation and status, with no GitHub call and no read budget.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

type runCounts986 struct {
	Repo         string                    `json:"repo"`
	Writes       map[string]map[string]int `json:"writes"`
	RowsExamined int                       `json:"rows_examined"`
	Complete     bool                      `json:"complete"`
}

func countsCall986(t *testing.T, s *Server, body string) (runCounts986, string) {
	t.Helper()
	resp := decodeQueryResp(t, issueCall(s, body))
	if resp.Refusal != "" {
		return runCounts986{}, resp.Refusal
	}
	var out runCounts986
	if err := json.Unmarshal([]byte(resp.Body), &out); err != nil {
		t.Fatalf("result %q: %v", resp.Body, err)
	}
	return out, ""
}

func TestForgeRunCounts986_TheDaemonsOwnRowsByOperationAndStatus(t *testing.T) {
	s, _, a := issueServer(t)
	s.agentRoleAllowlistForTest = func(context.Context, string) (agenttools.Allowlist, mcpGapReason) {
		return agenttools.Allowlist{Role: []string{"forge_run_counts"}}, mcpGapNone
	}
	daemon := func(tool, repo, status string) *persistence.ToolAuditEntry {
		return &persistence.ToolAuditEntry{TaskID: "t1", ToolName: tool,
			ToolInput:  `{"operation":"` + tool[len("forge_"):] + `","repo":"` + repo + `","number":1}`,
			ToolOutput: `{"role":"labeller","status":"` + status + `"}`}
	}
	for i := 0; i < 3; i++ {
		a.entries = append(a.entries, daemon("forge_add_labels", "o/r", "dry_run"))
	}
	a.entries = append(a.entries,
		daemon("forge_add_comment", "o/r", "dry_run"), daemon("forge_add_comment", "o/r", "refused"),
		daemon("forge_add_labels", "other/repo", "dry_run"), // another repository
		&persistence.ToolAuditEntry{TaskID: "t1", StepID: "label", ToolName: "forge_add_labels", // the agent's own row
			ToolInput: `{"labels":["bug"],"number":1,"repo":"o/r"}`, ToolOutput: `{"ok":true}`},
		&persistence.ToolAuditEntry{TaskID: "t1", ToolName: "forge_add_labels", ToolInput: `{"operation":"add_labels","repo":"o/r"}`,
			ToolOutput: `{"role":`}, // a daemon row that does not decode
		&persistence.ToolAuditEntry{TaskID: "t2", ToolName: "forge_add_labels", ToolInput: `{"operation":"add_labels","repo":"o/r"}`,
			ToolOutput: `{"status":"dry_run"}`}, // another task
	)
	s.forgeIssueResolver = nil // no provider: a GitHub call would fail
	got, refusal := countsCall986(t, s, `{"operation":"run_counts","repo":"o/r"}`)
	if refusal != "" {
		t.Fatalf("refused: %s", refusal)
	}
	if got.Writes["add_labels"]["dry_run"] != 3 || got.Writes["add_comment"]["dry_run"] != 1 || got.Writes["add_comment"]["refused"] != 1 {
		t.Fatalf("writes = %v", got.Writes)
	}
	if got.Writes["unreadable"]["unreadable"] != 1 {
		t.Fatalf("an undecodable daemon row must be counted as unreadable: %v", got.Writes)
	}
	if !got.Complete || got.Repo != "o/r" {
		t.Fatalf("counts = %+v", got)
	}
	// With no repository the project's one repository is used.
	if def, refusal := countsCall986(t, s, `{"operation":"run_counts"}`); refusal != "" || def.Writes["add_labels"]["dry_run"] != 3 {
		t.Fatalf("default repository: %+v (%s)", def, refusal)
	}
	// A repository outside the project is refused.
	if _, refusal := countsCall986(t, s, `{"operation":"run_counts","repo":"other/repo"}`); refusal == "" {
		t.Fatal("counts for a repository outside the project were returned")
	}
}

func TestForgeRunCounts986_ARoleWithoutTheToolIsRefused(t *testing.T) {
	s, _, _ := issueServer(t) // its roles hold the other forge tools, not forge_run_counts
	if w := issueCall(s, `{"operation":"run_counts","repo":"o/r"}`); w.Code != 403 {
		t.Fatalf("a role without forge_run_counts answered %d", w.Code)
	}
}

// Review ace5 F1: a history past the bound is reported partial, never as a
// complete count.
func TestForgeRunCounts986_AHistoryPastTheBoundIsPartial(t *testing.T) {
	s, _, a := issueServer(t)
	s.agentRoleAllowlistForTest = func(context.Context, string) (agenttools.Allowlist, mcpGapReason) {
		return agenttools.Allowlist{Role: []string{"forge_run_counts"}}, mcpGapNone
	}
	for i := 0; i < 3*registry.MaxGroomingCap+16; i++ {
		a.entries = append(a.entries, &persistence.ToolAuditEntry{TaskID: "t1", ToolName: "forge_add_labels",
			ToolInput: `{"operation":"add_labels","repo":"o/r"}`, ToolOutput: `{"status":"dry_run"}`})
	}
	got, refusal := countsCall986(t, s, `{"operation":"run_counts","repo":"o/r"}`)
	if refusal != "" || got.Complete {
		t.Fatalf("a full page reported complete: %+v (%s)", got, refusal)
	}
}

// Review ace5 F2: with no repository and several configured, the call is
// refused with a reason that says to name one.
func TestForgeRunCounts986_NoRepositoryAmongSeveralIsRefused(t *testing.T) {
	s, _, _ := issueServer(t)
	s.agentRoleAllowlistForTest = func(context.Context, string) (agenttools.Allowlist, mcpGapReason) {
		return agenttools.Allowlist{Role: []string{"forge_run_counts"}}, mcpGapNone
	}
	p := s.projectRegistry.GetProject("p")
	p.Forge.Issues.Repos = []string{"o/r", "o/other"}
	if _, refusal := countsCall986(t, s, `{"operation":"run_counts"}`); !strings.Contains(refusal, "name the repository") {
		t.Fatalf("refusal = %q", refusal)
	}
}

func TestForgeRunCounts1360_AuditFailureLogsCauseAndRefusesInPlainWords(t *testing.T) {
	s, _, a := issueServer(t)
	s.agentRoleAllowlistForTest = func(context.Context, string) (agenttools.Allowlist, mcpGapReason) {
		return agenttools.Allowlist{Role: []string{"forge_run_counts"}}, mcpGapNone
	}
	a.entries = append(a.entries, &persistence.ToolAuditEntry{TaskID: "t1", ToolName: "forge_add_labels",
		ToolInput: `{"operation":"add_labels","repo":"o/r"}`, ToolOutput: `{"status":"dry_run"}`})
	var logs strings.Builder
	s.logger = zerolog.New(&logs)
	a.logErr = errors.New("counts audit exploded sentinel")
	out, refusal := countsCall986(t, s, `{"operation":"run_counts","repo":"o/r"}`)
	if refusal == "" || out.Repo != "" {
		t.Fatalf("counts returned despite audit failure: %+v refusal %q", out, refusal)
	}
	if !strings.Contains(refusal, "could not record") || !strings.Contains(refusal, "nothing was changed") || !strings.Contains(refusal, "will not help") {
		t.Fatalf("refusal not plain words: %q", refusal)
	}
	if strings.Contains(refusal, "counts audit exploded sentinel") || strings.Contains(refusal, "blocked") {
		t.Fatalf("refusal leaks cause or old wording: %q", refusal)
	}
	line := logs.String()
	for _, want := range []string{`"level":"error"`, `"task_id":"t1"`, `"execution_id":"e1"`, `"operation":"run_counts"`, `"repo":"o/r"`, `"issue":0`, `counts audit exploded sentinel`} {
		if !strings.Contains(line, want) {
			t.Fatalf("error log missing %s: %s", want, line)
		}
	}
}
