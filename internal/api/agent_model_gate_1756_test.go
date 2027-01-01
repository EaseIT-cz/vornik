package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/counterfactual"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/stepoutcome"
	"vornik.io/vornik/internal/taskkeys"
)

const task1756 = "task_20261231000000_abcdef0123456789"

// registryOfModel1756 holds one project with one role that runs on model, for a
// test whose agent calls the proxy.
func registryOfModel1756(project, model string) *registry.Registry {
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{project: {ID: project, SwarmID: "s"}})
	registry.SeedSwarmsForTest(reg, map[string]*registry.Swarm{"s": {ID: "s", Roles: []registry.SwarmRole{{Name: "worker", Model: model}}}})
	return reg
}

// runningSteps1756 is the executor's record of the running steps; the models
// a task can run on are the real executor's answer.
type runningSteps1756 struct {
	ExecutorInterface
	steps map[string]stepoutcome.InFlightStep
}

func (e runningSteps1756) InFlightStep(id string) (stepoutcome.InFlightStep, bool) {
	s, ok := e.steps[id]
	return s, ok
}

func (e runningSteps1756) TaskModels(task *persistence.Task, swarm *registry.Swarm) []string {
	return executor.NewWithOptions(nil, nil, nil, nil, &executor.Config{
		AgentLLMEnv: map[string]string{"VORNIK_LLM_MODEL": "agents-default"}}).TaskModels(task, swarm)
}

// execRepo1756 answers for the task's execution.
type execRepo1756 struct {
	persistence.ExecutionRepository
	exec *persistence.Execution
	err  error
}

func (r execRepo1756) GetByTaskID(context.Context, string) (*persistence.Execution, error) {
	return r.exec, r.err
}

func (r execRepo1756) Get(context.Context, string) (*persistence.Execution, error) {
	return r.exec, r.err
}

// call1756 is one agent call. The zero value is an agent of project p1 whose
// running step the executor does not know.
type call1756 struct {
	step       stepoutcome.InFlightStep
	execErr    error
	taskErr    error
	payload    string // the task's
	origin     string // the task's
	project    string // the key's; "" is p1
	noExecutor bool
	person     bool // a person's key, not an agent's
	warm       bool // a warm-pool key from before 2027.1.0: a project's, no task's
	preview    bool
	headers    map[string]string
	model      string
	// defaultModel is the daemon's; "" is daemon-default.
	defaultModel string
}

func (c call1756) send() *httptest.ResponseRecorder {
	exec := execRepo1756{exec: &persistence.Execution{ID: "e1", TaskID: task1756, ProjectID: "p1"}, err: c.execErr}
	if c.execErr != nil {
		exec.exec = nil
	}
	tasks := &mocks.MockTaskRepository{GetFunc: func(context.Context, string) (*persistence.Task, error) {
		if c.taskErr != nil {
			return nil, c.taskErr
		}
		return &persistence.Task{ID: task1756, ProjectID: "p1", Payload: json.RawMessage(c.payload), GoalOrigin: c.origin}, nil
	}}
	def := "daemon-default"
	if c.defaultModel != "" {
		def = c.defaultModel
	}
	opts := []ServerOption{WithChatProvider(&namedSub{name: "p", model: def}), WithTaskRepository(tasks), WithExecutionRepository(exec)}
	if !c.noExecutor {
		steps := map[string]stepoutcome.InFlightStep{}
		if c.step.Role != "" {
			steps["e1"] = c.step
		}
		opts = append(opts, WithExecutor(runningSteps1756{steps: steps}))
	}
	if c.preview {
		opts = append(opts, WithModelsCheckedByProvider())
	}
	s := NewServer(opts...)
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"p1": {ID: "p1", SwarmID: "s"}, "swarmless": {ID: "swarmless", SwarmID: "gone"}})
	registry.SeedSwarmsForTest(reg, map[string]*registry.Swarm{"s": {ID: "s", Roles: []registry.SwarmRole{
		{Name: "worker", Model: "local", ModelFallback: "local-backup"}, {Name: "boss", Model: "boss-model"}, {Name: "plain"}}}})
	s.projectRegistry = reg

	key := &persistence.APIKey{ID: "k-agent", Name: persistence.TaskKeyNamePrefix + task1756, ProjectID: "p1"}
	if c.project != "" {
		key.ProjectID = c.project
	}
	if c.person {
		key.Name = "open-webui"
	}
	if c.warm {
		key.Name = taskkeys.WarmAgentKeyNamePrefix + "p1:worker"
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"`+c.model+`","messages":[{"role":"user","content":"hi"}]}`))
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	req = req.WithContext(context.WithValue(req.Context(), identityKey,
		&auth.Identity{BoundProjectID: key.ProjectID, Extra: map[string]any{auth.ExtraDBKeyRow: key}}))
	rec := httptest.NewRecorder()
	s.ChatCompletions(rec, asModelCaller(req))
	return rec
}

// GitHub #1756 (security audit #1697): the per-task key is bound to a project
// and a task, not to a model. An agent with a shell sent its project's data to
// any model of any configured provider.
func TestAgentUsesOnlyTheModelsOfItsRole_1756(t *testing.T) {
	worker := func(model string) stepoutcome.InFlightStep {
		return stepoutcome.InFlightStep{StepID: "run", Role: "worker", Model: model}
	}
	const remote = "remote/expensive"
	dbDown := errors.New("connection reset")
	override := `{"context":{"operator_model_override":{"worker":"chosen-by-operator"}}}`
	attempt := `{"context":{"task_model":"attempt-model"}}`
	replay := `{"context":{"counterfactual":{"is_replay":true,"model_override_all_roles":"replay-model"}}}`

	for name, tc := range map[string]struct {
		call   call1756
		served string // the model that answered; "" when refused
		code   string // the refusal's
	}{
		// The step is known.
		"the role's model":                             {call1756{step: worker("local"), model: "local"}, "local", ""},
		"the role's backup model":                      {call1756{step: worker("local"), model: "local-backup"}, "local-backup", ""},
		"the model of an override":                     {call1756{step: worker("chosen-by-operator"), model: "chosen-by-operator"}, "chosen-by-operator", ""},
		"the role's own model under an override":       {call1756{step: worker("chosen-by-operator"), model: "local"}, "local", ""},
		"no model named: the step's, not the daemon's": {call1756{step: worker("local")}, "local", ""},
		"another model":                                {call1756{step: worker("local"), model: remote}, "", "MODEL_NOT_ALLOWED"},
		"another role's model":                         {call1756{step: worker("local"), model: "boss-model"}, "", "MODEL_NOT_ALLOWED"},
		"a person's key is not checked":                {call1756{step: worker("local"), person: true, model: remote}, remote, ""},
		"a preview's provider has its own check":       {call1756{preview: true, noExecutor: true, model: remote}, remote, ""},
		"the project comes from the key, not a header": {call1756{model: remote, headers: map[string]string{"X-Vornik-Role": "boss"}}, "", "MODEL_NOT_ALLOWED"},

		// The step is not known: it ended, the daemon started again, or
		// another node answers.
		"unknown step, another model":             {call1756{model: remote}, "", "MODEL_NOT_ALLOWED"},
		"unknown step, a role's model":            {call1756{model: "local"}, "local", ""},
		"unknown step, a role's backup model":     {call1756{model: "local-backup"}, "local-backup", ""},
		"unknown step, the agents' default":       {call1756{model: "agents-default"}, "agents-default", ""},
		"unknown step, no model named":            {call1756{}, "", "MODEL_NOT_ALLOWED"},
		"no model named, a role uses the default": {call1756{defaultModel: "local"}, "local", ""},
		"unknown step, an operator's override":    {call1756{payload: override, model: "chosen-by-operator"}, "chosen-by-operator", ""},
		"unknown step, an attempts branch":        {call1756{payload: attempt, model: "attempt-model"}, "attempt-model", ""},
		"unknown step, a replay":                  {call1756{payload: replay, origin: counterfactual.GoalOriginCounterfactual, model: "replay-model"}, "replay-model", ""},
		"unknown step, a replay not the engine's": {call1756{payload: replay, model: "replay-model"}, "", "MODEL_NOT_ALLOWED"},
		"before the step's model is noted":        {call1756{step: worker(""), model: remote}, "", "MODEL_NOT_ALLOWED"},
		"before the model is noted, the role's":   {call1756{step: worker(""), model: "local"}, "local", ""},
		"no execution":                            {call1756{execErr: persistence.ErrNotFound, model: remote}, "", "MODEL_NOT_ALLOWED"},
		"a node without an executor":              {call1756{noExecutor: true, model: remote}, "", "MODEL_NOT_ALLOWED"},
		"a node without an executor, the role's":  {call1756{noExecutor: true, model: "local-backup"}, "local-backup", ""},
		"a warm-pool key, a role's model":         {call1756{warm: true, model: "local"}, "local", ""},
		"a warm-pool key, another model":          {call1756{warm: true, model: remote}, "", "MODEL_NOT_ALLOWED"},

		// A lookup failed.
		"execution unread, another model":     {call1756{execErr: dbDown, model: remote}, "", "MODEL_CHECK_UNAVAILABLE"},
		"execution unread, the role's model":  {call1756{execErr: dbDown, model: "local"}, "local", ""},
		"execution unread, no model named":    {call1756{execErr: dbDown}, "", "MODEL_CHECK_UNAVAILABLE"},
		"a known step, the swarm not loaded":  {call1756{step: worker("local"), project: "swarmless", model: "local-backup"}, "", "MODEL_CHECK_UNAVAILABLE"},
		"its own model, the swarm not loaded": {call1756{step: worker("local"), project: "swarmless", model: "local"}, "local", ""},
		"task unread, another model":          {call1756{taskErr: dbDown, model: "chosen-by-operator"}, "", "MODEL_CHECK_UNAVAILABLE"},
		"task unread, the role's model":       {call1756{taskErr: dbDown, model: "local"}, "local", ""},
		"unknown project":                     {call1756{project: "elsewhere", model: "local"}, "", "MODEL_CHECK_UNAVAILABLE"},
		"a project whose swarm is not loaded": {call1756{project: "swarmless", model: "local"}, "", "MODEL_CHECK_UNAVAILABLE"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := tc.call.send()
			body := rec.Body.String()
			switch tc.code {
			case "":
				require.Equal(t, http.StatusOK, rec.Code, body)
				assert.Contains(t, body, "p:"+tc.served)
			case "MODEL_NOT_ALLOWED":
				require.Equal(t, http.StatusForbidden, rec.Code, body)
				assert.Contains(t, body, tc.code)
			default:
				require.Equal(t, http.StatusServiceUnavailable, rec.Code, body)
				assert.Contains(t, body, tc.code)
			}
		})
	}
}

// The agent's client reads only the refusal's message, and the executor runs
// the step again only for a message it takes for a passing failure. So a short
// database error must read as one, also where the task and the execution of the
// headers are checked, which answered "not found"; a refused model must not.
func TestAgentModelRefusal_WhatIsTriedAgain_1756(t *testing.T) {
	dbDown := errors.New("connection reset")
	headers := map[string]string{"X-Vornik-Task-ID": task1756, "X-Vornik-Execution-ID": "e1"}
	for name, tc := range map[string]struct {
		call  call1756
		again bool
	}{
		"the execution lookup failed":       {call1756{execErr: dbDown, model: "x"}, true},
		"the header's execution is unread":  {call1756{execErr: dbDown, model: "local", headers: headers}, true},
		"the header's task is unread":       {call1756{taskErr: dbDown, model: "local", headers: headers}, true},
		"the header's execution is unknown": {call1756{execErr: persistence.ErrNotFound, model: "local", headers: headers}, false},
		"the model is not the role's":       {call1756{model: "x"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			rec := tc.call.send()
			var reply struct {
				Error struct{ Message string } `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &reply))
			require.GreaterOrEqual(t, rec.Code, 400)
			assert.Equal(t, tc.again, chat.IsUpstreamInfraError(errors.New("LLM call failed: "+reply.Error.Message)), reply.Error.Message)
		})
	}
}

// A model name is the agent's own text: up to the body's 32 MiB went into the
// log and the answer.
func TestAgentModelRefusal_CutsALongName_1756(t *testing.T) {
	long := strings.Repeat("x", 1<<20)
	for name, step := range map[string]stepoutcome.InFlightStep{"known step": {StepID: "run", Role: "worker", Model: "local"}, "unknown step": {}} {
		t.Run(name, func(t *testing.T) {
			rec := call1756{step: step, model: long}.send()
			require.Equal(t, http.StatusForbidden, rec.Code)
			require.Less(t, rec.Body.Len(), 1000)
		})
	}
}
