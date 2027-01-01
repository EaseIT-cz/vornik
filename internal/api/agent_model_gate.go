package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/stepoutcome"
	"vornik.io/vornik/internal/textutil"
)

// stepModelSource says which role and model the running step of an execution
// was started with, and which models a task's steps can start with. The
// daemon's executor is the one implementation.
type stepModelSource interface {
	InFlightStep(executionID string) (stepoutcome.InFlightStep, bool)
	TaskModels(task *persistence.Task, swarm *registry.Swarm) []string
}

var _ stepModelSource = (*executor.Executor)(nil)

// WithModelsCheckedByProvider says that the server's chat provider itself
// admits only the models its agents may use, so agentStepModel does not run:
// a workflow preview (service.previewModel). No other server may set it.
func WithModelsCheckedByProvider() ServerOption {
	return func(s *Server) { s.modelsCheckedByProvider = true }
}

// modelRefusal is why an agent may not use the model it asked for.
type modelRefusal struct {
	status        int
	code, message string
}

// modelCheckUnavailable refuses a model that a lookup failure kept the daemon
// from judging. The agent's client looks at the message only, not at the
// status, and the executor runs the step again when the message holds a mark of
// a passing failure (chat.IsUpstreamInfraError): "gateway error 503".
func modelCheckUnavailable(what string) *modelRefusal {
	return &modelRefusal{http.StatusServiceUnavailable, "MODEL_CHECK_UNAVAILABLE",
		"gateway error 503: " + what + "; this is temporary, try again"}
}

// agentStepModel is the model an agent's call goes to (GitHub #1756). The key
// is bound to a task, not to a model, so an agent with a shell could send its
// project's data to any model of any configured provider.
//
// While the executor knows the running step, the agent may use the model the
// step was started with, whatever chose it (the role, an operator's override,
// an `attempts` branch, a replay), and its role's model and backup model. A
// call that names no model gets the step's.
//
// When the step is not known (a restart before the step is taken up again, a
// step that has ended, a node without the executor), the agent may use what
// any role of its project could start this task on (taskModels). A call that
// names no model then asks for the daemon's default, which must be one of those.
// A model that a failed lookup keeps from being judged is refused for the
// moment. Nothing passes unchecked.
// see LLD § https://docs.vornik.io
func (s *Server) agentStepModel(r *http.Request, asked string) (model string, refusal *modelRefusal) {
	if s.modelsCheckedByProvider {
		return asked, nil
	}
	ctx := r.Context()
	taskID, _ := taskScopedKeyBinding(r)
	// The key's own project, so that a failed lookup does not lose it.
	projectID := agentKeyProject(ctx)
	var swarm *registry.Swarm
	if s.projectRegistry != nil {
		_, swarm, _ = s.projectRegistry.GetProjectWithSwarm(projectID)
	}
	step, lookupErr := s.runningStep(ctx, taskID)
	wanted := asked
	if step.Model == "" && asked == "" {
		wanted = s.chatProvider.Model()
	}
	named := textutil.TruncateBytes(wanted, 200) // the agent's own text, of any length
	log := s.logger.Warn().Str("task_id", taskID).Str("project_id", projectID).Str("model", named)

	if step.Model != "" {
		if asked == "" || asked == step.Model {
			return step.Model, nil
		}
		if swarm == nil {
			log.Msg("agent model gate: refused for now, the project or its swarm is not known")
			return "", modelCheckUnavailable("the project's roles are not known to the daemon")
		}
		for _, role := range swarm.Roles {
			if role.Name == step.Role && (asked == role.Model || asked == role.ModelFallback) {
				return asked, nil
			}
		}
		log.Str("role", step.Role).Str("step_model", step.Model).Msg("agent model gate: refused")
		return "", &modelRefusal{http.StatusForbidden, "MODEL_NOT_ALLOWED", fmt.Sprintf(
			"the role %q runs on the model %q; its agent may use that model and the role's backup model, not %q", step.Role, step.Model, named)}
	}

	if swarm == nil {
		log.Msg("agent model gate: refused, the project or its swarm is not known")
		return "", modelCheckUnavailable("the project's roles are not known to the daemon")
	}
	allowed, taskErr := s.taskModels(ctx, taskID, swarm)
	if slices.Contains(allowed, wanted) {
		return asked, nil
	}
	if lookupErr == nil {
		lookupErr = taskErr
	}
	if lookupErr != nil {
		log.Err(lookupErr).Msg("agent model gate: refused for now, the task could not be read")
		return "", modelCheckUnavailable("the daemon could not read the task's model")
	}
	log.Msg("agent model gate: refused; the running step is not known, and no role of the project uses the model")
	return "", &modelRefusal{http.StatusForbidden, "MODEL_NOT_ALLOWED", fmt.Sprintf(
		"no role of the project %q may use the model %q for this task", projectID, named)}
}

// agentKeyProject is the project the request's key is bound to.
func agentKeyProject(ctx context.Context) string {
	if id := IdentityFromContext(ctx); id != nil {
		if row, _ := id.Extra[auth.ExtraDBKeyRow].(*persistence.APIKey); row != nil {
			return row.ProjectID
		}
	}
	return ""
}

// runningStep is the step the executor runs for the task now, zero when it
// knows none. err is a lookup that failed, not one that found nothing.
func (s *Server) runningStep(ctx context.Context, taskID string) (step stepoutcome.InFlightStep, err error) {
	steps, ok := s.executor.(stepModelSource)
	if !ok || taskID == "" || s.executionRepo == nil {
		return step, nil
	}
	exec, err := s.executionRepo.GetByTaskID(ctx, taskID)
	if err != nil && !isNotFound(err) {
		return step, err
	}
	if exec != nil {
		step, _ = steps.InFlightStep(exec.ID)
	}
	return step, nil
}

// taskModels is every model a role of swarm could run this task on. The task
// is read for an override, an `attempts` branch's model and a replay's model.
// On err they are missing from the list.
func (s *Server) taskModels(ctx context.Context, taskID string, swarm *registry.Swarm) (models []string, err error) {
	var task *persistence.Task
	if taskID != "" && s.taskRepo != nil {
		if task, err = s.taskRepo.Get(ctx, taskID); isNotFound(err) {
			err = nil
		}
	}
	if steps, ok := s.executor.(stepModelSource); ok {
		return steps.TaskModels(task, swarm), err
	}
	for _, role := range swarm.Roles { // a node that runs no agents
		models = append(models, role.Model, role.ModelFallback)
	}
	return models, err
}
