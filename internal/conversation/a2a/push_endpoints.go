package a2a

// pushNotificationConfig set/get endpoints — the A2A spec's
// tasks/pushNotificationConfig surface, REST-shaped to match vornik's A2A
// surface. Lets a caller register / inspect a task's webhook AFTER
// submission (the submit body also accepts it inline).
//
//   POST /a2a/v1/agents/<p>/<wf>/tasks/<id>/pushNotificationConfig  {url, token?}
//   GET  /a2a/v1/agents/<p>/<wf>/tasks/<id>/pushNotificationConfig

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"vornik.io/vornik/internal/persistence"
)

type pushConfigBody struct {
	URL   string `json:"url"`
	Token string `json:"token,omitempty"`
}

// pushConfigResponse intentionally omits the token: it's a caller-supplied
// secret, and echoing it back on GET would turn the endpoint into a token
// oracle. The caller already knows the token it set; we only confirm the
// target url + that a config exists.
type pushConfigResponse struct {
	TaskID     string `json:"taskId"`
	URL        string `json:"url"`
	Configured bool   `json:"configured"`
}

// handlePushConfig dispatches the set (POST) / get (GET) of a task's webhook
// config. Both verify the task is the agent's and the caller's (404 otherwise,
// without leaking out-of-scope existence — mirrors the SSE handler).
func (h *Handler) handlePushConfig(w http.ResponseWriter, r *http.Request, agent *PublishedAgent, taskID string) {
	if h.PushConfigStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PUSH_UNSUPPORTED", "pushNotificationConfig is not configured on this daemon")
		return
	}
	if !h.taskInScope(r.Context(), agent, taskID) {
		// 503 when the lookup surface isn't wired; otherwise 404 (the
		// helper can't distinguish, so it returns false either way — treat
		// as not-found, the safe default that doesn't leak existence).
		if streamDeps == nil || streamDeps.Tasks == nil {
			writeError(w, http.StatusServiceUnavailable, "NOT_CONFIGURED", "task lookup not configured on this daemon")
			return
		}
		writeError(w, http.StatusNotFound, "NOT_FOUND", "task "+taskID+" not found")
		return
	}

	switch r.Method {
	case http.MethodPost:
		h.handlePushConfigSet(w, r, taskID)
	case http.MethodGet:
		h.handlePushConfigGet(w, r, taskID)
	default:
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST to set or GET to read")
	}
}

func (h *Handler) handlePushConfigSet(w http.ResponseWriter, r *http.Request, taskID string) {
	var body pushConfigBody
	rc := http.MaxBytesReader(w, r.Body, 1<<16)
	defer func() { _ = rc.Close() }()
	dec := json.NewDecoder(rc)
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid JSON body")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "VALIDATION_ERROR", "invalid JSON body")
		return
	}
	if err := ValidateWebhookURL(body.URL); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "VALIDATION_ERROR", err.Error())
		return
	}
	if err := h.PushConfigStore.Set(r.Context(), persistence.A2APushConfig{
		TaskID: taskID, URL: body.URL, Token: body.Token,
	}); err != nil {
		h.Logger.Warn().Err(err).Str("task_id", taskID).Msg("a2a: pushNotificationConfig set failed")
		writeError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to persist push config")
		return
	}
	writeJSON(w, http.StatusOK, pushConfigResponse{TaskID: taskID, URL: body.URL, Configured: true})
}

func (h *Handler) handlePushConfigGet(w http.ResponseWriter, r *http.Request, taskID string) {
	cfg, err := h.PushConfigStore.Get(r.Context(), taskID)
	if err != nil || cfg == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "no pushNotificationConfig set for task "+taskID)
		return
	}
	writeJSON(w, http.StatusOK, pushConfigResponse{TaskID: taskID, URL: cfg.URL, Configured: true})
}

// taskInScope reports whether taskID exists AND belongs to the agent's
// project and to the caller. Reuses the SSE bridge's task lookup (streamDeps). Returns false
// (caller maps to 404/503) when the lookup isn't wired or the task is
// out-of-scope — never leaks the existence of another project's task.
func (h *Handler) taskInScope(ctx context.Context, agent *PublishedAgent, taskID string) bool {
	if streamDeps == nil || streamDeps.Tasks == nil {
		return false
	}
	task, err := streamDeps.Tasks.Get(ctx, taskID)
	if err != nil || task == nil {
		return false
	}
	return h.taskVisible(ctx, task, agent)
}

type callerKeyCtx struct{}

// ContextWithCallerKey names the API key a request came with. The api package
// sets it for a caller with a database key of its own, and leaves it out for
// an operator. This package cannot read the identity itself (import cycle).
func ContextWithCallerKey(ctx context.Context, keyID string) context.Context {
	return context.WithValue(ctx, callerKeyCtx{}, keyID)
}

// taskVisible is the one answer to "may this caller see this task": the
// agent's own (taskBelongsToAgent), and, for a caller with a key of its own,
// one that key created (GitHub #1745). A task with no recorded key stays
// visible to every caller of the workflow. A rotation moves a key's tasks to
// the new key (persistence.RotationMoves), so a rotated caller keeps them; a
// key made anew does not get them, and the log line says why.
func (h *Handler) taskVisible(ctx context.Context, task *persistence.Task, agent *PublishedAgent) bool {
	if !taskBelongsToAgent(task, agent) {
		return false
	}
	caller, _ := ctx.Value(callerKeyCtx{}).(string)
	if caller == "" || task.CreatedByAPIKeyID == nil || *task.CreatedByAPIKeyID == "" || *task.CreatedByAPIKeyID == caller {
		return true
	}
	h.Logger.Info().Str("task_id", task.ID).Str("api_key_id", caller).Str("created_by_api_key_id", *task.CreatedByAPIKeyID).
		Msg("a2a: a key asked for a task that another key created; answered not found")
	return false
}

// taskBelongsToAgent is the scope rule for a task reached through an A2A
// agent's routes: the task is in the agent's project AND ran the agent's
// workflow. Project alone let a caller read a task of another workflow (one
// with an answer policy, through one without), or any task of the project
// (security review of e729b6d04, finding 1; #614). A task with no recorded
// workflow was not submitted through an agent and is out of scope.
func taskBelongsToAgent(task *persistence.Task, agent *PublishedAgent) bool {
	return task != nil && agent != nil && task.ProjectID == agent.ProjectID &&
		task.WorkflowID != nil && *task.WorkflowID == agent.WorkflowID
}
