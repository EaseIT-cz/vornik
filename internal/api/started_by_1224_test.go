package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1224: the viewer rule. A name goes only to a caller who may read the
// accounts page; an agent's key never gets one, whatever else it carries.
func TestStartedByViewer1224(t *testing.T) {
	agent := sessionRequest("admin", nil)
	agent = agent.WithContext(context.WithValue(agent.Context(), identityKey, &auth.Identity{Extra: map[string]any{
		auth.ExtraSessionRole: "admin", auth.ExtraDBKeyRow: &persistence.APIKey{Name: "agent:task_1"}}}))
	authOff := httptest.NewRequest(http.MethodGet, "/", nil)
	authOff = authOff.WithContext(ContextWithAuthEnabled(authOff.Context(), false))
	for name, c := range map[string]struct {
		r               *http.Request
		names, missions bool
		user            string
	}{
		"admin session":     {sessionRequest("admin", []string{"*"}), true, true, "owner"},
		"project user":      {sessionRequest("user", []string{"p"}), false, false, "owner"},
		"managed owner":     {sessionRequest("tenant_admin", []string{"*"}), false, false, "owner"},
		"an agent's key":    {agent, false, false, ""},
		"sign-in off":       {authOff, true, true, ""},
		"a project's key":   {func() *http.Request { r := sessionRequest("", []string{"p"}); return r }(), false, false, "owner"},
		"admin-class key":   {adminKeyRequest1224(), true, true, ""},
		"unscoped, no role": {sessionRequest("", nil), false, false, "owner"},
	} {
		v := StartedByViewer(c.r, func(k string) bool { return k == "admin-key" })
		if v.Names != c.names || v.Missions != c.missions || v.UserID != c.user {
			t.Errorf("%s: names=%v missions=%v user=%q, want %v %v %q", name, v.Names, v.Missions, v.UserID, c.names, c.missions, c.user)
		}
	}
	if v := StartedByViewer(sessionRequest("user", []string{"p"}), nil); v.Project("other") || !v.Project("p") {
		t.Error("a project user may open exactly their project")
	}
}

func adminKeyRequest1224() *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	return r.WithContext(ContextWithAPIKeyForTesting(ContextWithAuthEnabled(r.Context(), true), "admin-key"))
}

func TestStartedBy1224_InTheAPI(t *testing.T) {
	who := "user:user_ada"
	task := &persistence.Task{ID: "task-1", ProjectID: "p", CreatedByActor: &who, GoalOrigin: persistence.TaskGoalOriginUI,
		CreationSource: persistence.TaskCreationSourceUser, Status: persistence.TaskStatusQueued}
	s := NewServer(WithTaskRepository(oneTaskRepo1224{task: task}), WithFeatureIdentityDeps(people1224{}, nil, nil))
	for role, want := range map[string]string{"admin": "Ada, through the console", "user": "Another person, through the console"} {
		for _, path := range []string{"/api/v1/projects/p/tasks/task-1", "/api/v1/projects/p/tasks"} {
			req := sessionRequest(role, []string{"p"})
			req.URL.Path = path
			rec := httptest.NewRecorder()
			var got struct {
				StartedBy map[string]string `json:"startedBy"`
				Tasks     []struct {
					StartedBy map[string]string `json:"startedBy"`
				} `json:"tasks"`
			}
			if path == "/api/v1/projects/p/tasks" {
				s.ListTasks(rec, req)
			} else {
				s.GetTask(rec, req)
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
				t.Fatal(path, rec.Code, err, rec.Body.String())
			}
			if len(got.Tasks) == 1 {
				got.StartedBy = got.Tasks[0].StartedBy
			}
			if got.StartedBy["text"] != want {
				t.Errorf("%s as %s: startedBy %v, want %q", path, role, got.StartedBy, want)
			}
		}
	}
}

type oneTaskRepo1224 struct {
	persistence.TaskRepository
	task *persistence.Task
}

func (r oneTaskRepo1224) Get(context.Context, string) (*persistence.Task, error) { return r.task, nil }
func (r oneTaskRepo1224) List(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) {
	return []*persistence.Task{r.task}, nil
}
func (r oneTaskRepo1224) Count(context.Context, persistence.TaskFilter) (int64, error) { return 1, nil }

type people1224 struct{ persistence.IdentityRepository }

func (people1224) ListUsers(context.Context) ([]persistence.UserAdminView, error) {
	return []persistence.UserAdminView{{UserID: "user_ada", DisplayName: "Ada", Identities: []persistence.UserIdentityRef{{Channel: "github"}}}}, nil
}
