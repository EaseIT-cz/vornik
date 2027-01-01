package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// The API side of a workflow preview: one run of a definition that no person
// has approved yet (GitHub #992). Its agent key never reaches the daemon's own
// server. AuthMiddleware hands it to a second Server, built for that one run
// with what a preview may use, through PreviewRoutes.
// see LLD § https://docs.vornik.io, "Correction 2026-12-25 (#992)"

// WithPreviewHandler wires the running previews: f returns the handler of a
// preview's task, or nil when that preview is not running.
func WithPreviewHandler(f func(taskID string) http.Handler) ServerOption {
	return func(s *Server) { s.previewHandler = f }
}

func (c AuthConfig) previewHandler(taskID string) http.Handler {
	if c.PreviewHandler == nil {
		return nil
	}
	return c.PreviewHandler(taskID)
}

// PreviewRoutes is every route a preview's agent has. The list is the allow-list:
// a route added to the daemon later is refused here until someone adds it, and
// adding one means asking what it can leave behind.
func (s *Server) PreviewRoutes() http.Handler {
	return ProjectAuthMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		if rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/projects/"); ok {
			_, tail, _ := strings.Cut(rest, "/")
			route = r.Method + " project:" + tail
		}
		switch route {
		case "POST /api/v1/chat/completions", "POST /v1/chat/completions":
			s.ChatCompletions(w, r)
		case "GET project:mcp/tools":
			s.ListMCPTools(w, r)
		case "POST project:mcp/tools/call":
			s.CallMCPTool(w, r)
		case "POST project:api/query":
			s.AgentQueryAPI(w, r)
		case "GET project:api/providers":
			s.AgentListAPIProviders(w, r)
		default:
			respondError(w, http.StatusForbidden, "NOT_IN_A_PREVIEW", "a workflow preview may not use this route")
		}
	}))
}

// PreviewAnswer is what the preview's workflow would have returned to the
// assistant, judged by the same egress checks as `result`; refusal says why
// there is none.
func (s *Server) PreviewAnswer(ctx context.Context, task *persistence.Task, wf *registry.Workflow) (doc any, refusal string) {
	res := s.resolveBrokerEgress(ctx, task, wf)
	if res.errorClass != "" {
		return nil, res.errorClass
	}
	if why := s.agentEgressRefusal(task.ProjectID, wf.ID, res.doc); why != "" {
		return nil, why
	}
	return res.doc, ""
}

// BrokerTaskPayload is the payload of a broker task that runs wf on inputs:
// validated against its input schema, x-untrusted values wrapped, as
// createBrokerTask builds it. For a preview, which has no task in the daemon's
// database and so does not go through the task creator.
func BrokerTaskPayload(wf *registry.Workflow, inputs json.RawMessage) ([]byte, error) {
	valid, err := validateBrokerInputs(wf, inputs)
	if err != nil {
		return nil, err
	}
	prompt, err := renderBrokerPrompt(wf, valid)
	if err != nil {
		return nil, fmt.Errorf("render the prompt: %w", err)
	}
	return json.Marshal(map[string]any{
		"taskType":   "broker",
		"workflowId": wf.ID,
		"context": map[string]any{
			"prompt": prompt, "broker_inputs": valid, "broker": map[string]any{"workflow": wf.ID},
		},
	})
}
