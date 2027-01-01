package api

// GitHub #986 (github-app-channel design, amendment "the report's write
// counts come from the daemon"): forge_run_counts returns, for one
// repository, the calling task's own daemon audit rows of the forge write
// tools, by operation and status. It calls nothing on GitHub and spends
// nothing of the forge read budget. Only rows with no step id count (the
// daemon's own; #985); a daemon row that does not decode is counted as
// unreadable, never dropped; complete is false when the history did not fit
// the cap check's bound.

import (
	"encoding/json"
	"net/http"
	"strings"

	"vornik.io/vornik/internal/registry"
)

const forgeRunCountsOp = "run_counts"

// forgeRunCountsWriteOps are the operations whose rows are counted.
var forgeRunCountsWriteOps = []string{"add_labels", "set_labels", "move_label", "add_comment", "close_issue"}

type forgeRunCounts struct {
	Repo         string                    `json:"repo"`
	Writes       map[string]map[string]int `json:"writes"`
	RowsExamined int                       `json:"rows_examined"`
	Complete     bool                      `json:"complete"`
}

func (s *Server) serveForgeRunCounts(w http.ResponseWriter, r *http.Request, project string, actx agentAPIContext, req forgeIssueRequest) {
	tool := "forge_" + forgeRunCountsOp
	p := s.projectRegistry.GetProject(project)
	repo := strings.TrimSpace(req.Repo)
	if repo == "" && p != nil {
		// The project's one repository, so the model cannot filter out its
		// own rows by naming another (review b5f2 F4).
		if repos := p.ForgeRepos(); len(repos) == 1 {
			repo = repos[0]
		}
	}
	audit := forgeIssueAudit{Operation: forgeRunCountsOp, Repo: repo}
	refuse := func(reason string) {
		_ = s.logForgeIssueAudit(r.Context(), project, actx, tool, audit, "refused")
		respondJSON(w, 200, AgentQueryResponse{Refusal: reason})
	}
	if p != nil && repo == "" {
		refuse("name the repository: this project has several forge repositories")
		return
	}
	if p == nil || !p.ForgeIssueRepoAllowed(repo) {
		refuse("Forge repo is outside project configured repos")
		return
	}
	tools := make([]string, 0, len(forgeRunCountsWriteOps))
	for _, op := range forgeRunCountsWriteOps {
		tools = append(tools, "forge_"+op)
	}
	rows, complete, err := s.taskToolAuditRows(r.Context(), actx.taskID, tools, 3*registry.MaxGroomingCap+16)
	if err != nil {
		refuse("this run's write counts could not be read")
		return
	}
	out := forgeRunCounts{Repo: repo, Writes: map[string]map[string]int{}, Complete: complete}
	add := func(op, status string) {
		if out.Writes[op] == nil {
			out.Writes[op] = map[string]int{}
		}
		out.Writes[op][status]++
	}
	for _, row := range rows {
		if row.StepID != "" {
			continue // the agent runtime's own record of the call
		}
		out.RowsExamined++
		var in struct {
			Operation string `json:"operation"`
			Repo      string `json:"repo"`
		}
		var res struct {
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(row.ToolInput), &in) != nil || json.Unmarshal([]byte(row.ToolOutput), &res) != nil || in.Operation == "" || res.Status == "" {
			add("unreadable", "unreadable")
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(in.Repo), repo) {
			continue
		}
		add(in.Operation, res.Status)
	}
	// The daemon's own numbers, not third-party text: returned unwrapped with
	// provenance daemon, as other daemon-produced forge results are.
	raw, err := json.Marshal(out)
	if err != nil {
		refuse("this run's write counts could not be encoded")
		return
	}
	audit.Bytes = len(raw)
	if err := s.logForgeIssueAudit(r.Context(), project, actx, tool, audit, "ok"); err != nil {
		s.logForgeIssueAuditUnavailable(actx, audit, err, "ok")
		respondJSON(w, 200, AgentQueryResponse{Refusal: forgeIssueAuditUnavailableRefusal()})
		return
	}
	respondJSON(w, 200, AgentQueryResponse{Body: string(raw), Provenance: "daemon", Bytes: len(raw)})
}
