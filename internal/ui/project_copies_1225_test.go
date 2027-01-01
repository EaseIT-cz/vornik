package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1225 (security and tenancy design, amendment 2026-12-21; found at
// production: a prospect's project user got 403 opening /ui/workflows/adaptive).
// A project user reads the definitions their projects use and edits their
// text through a project copy. Driven through the console's real wrapper
// with a project user's session.

type copiesUserBackend struct{ projects []string }

func (copiesUserBackend) Name() string { return "session" }
func (b copiesUserBackend) Authenticate(context.Context, auth.Credential) (*auth.Identity, error) {
	return &auth.Identity{Backend: "session", Projects: b.projects,
		Extra: map[string]any{auth.ExtraSessionRole: auth.RoleUser, auth.ExtraSessionUserID: "u-ana"}}, nil
}

func userRequest(method, target string, projects []string, form url.Values) *http.Request {
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.AddCookie(&http.Cookie{Name: "vornik_session", Value: "session"})
	req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("session"))
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	var captured *http.Request
	api.AuthMiddleware(api.AuthConfig{Enabled: true, SessionBackend: copiesUserBackend{projects: projects}})(
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { captured = r })).ServeHTTP(httptest.NewRecorder(), req)
	return captured
}

// copiesFixture: projects p1 and p2 share swarm s1 and workflow edit-wf;
// other-wf is used by nobody.
func copiesFixture(t *testing.T) (string, http.Handler) {
	t.Helper()
	root := writeWorkflowFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects", "p2.yaml"), []byte("projectId: p2\nswarmId: s1\ndefaultWorkflowId: edit-wf\n"), 0o600))
	raw, err := os.ReadFile(filepath.Join(root, "workflows", "edit-wf.md"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "workflows", "other-wf.md"),
		[]byte(strings.Replace(string(raw), "workflowId: edit-wf", "workflowId: other-wf", 1)), 0o600))
	server, _ := workflowEditServer(t, root)
	return root, server.Handler()
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func readCfg(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	require.NoError(t, err)
	return strings.ReplaceAll(string(b), `"`, "") // the YAML writer may quote a scalar
}

func TestProjectCopies1225_UserReadsOnlyTheirDefinitions(t *testing.T) {
	_, h := copiesFixture(t)
	p1 := []string{"p1"}
	rec := serve(h, userRequest(http.MethodGet, "/workflows/edit-wf/edit", p1, nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `name="stepPrompt_plan"`)
	require.Equal(t, http.StatusOK, serve(h, userRequest(http.MethodGet, "/workflows/edit-wf/graph", p1, nil)).Code)
	require.Equal(t, http.StatusOK, serve(h, userRequest(http.MethodGet, "/swarms/s1/edit", p1, nil)).Code)
	require.Equal(t, http.StatusNotFound, serve(h, userRequest(http.MethodGet, "/workflows/other-wf/edit", p1, nil)).Code)
	list := serve(h, userRequest(http.MethodGet, "/workflows", p1, nil)).Body.String()
	require.Contains(t, list, "edit-wf")
	require.NotContains(t, list, "other-wf")
	// A user in no project reaches nothing.
	require.Equal(t, http.StatusNotFound, serve(h, userRequest(http.MethodGet, "/workflows/edit-wf/edit", nil, nil)).Code)
	// Everything else under the roots stays refused.
	for _, p := range []string{"/workflows/edit-wf/clone", "/workflows/new", "/workflows/edit-wf/delete", "/workflows/edit-wf/schema", "/workflows/edit-wf/graph/node", "/swarms/s1/clone", "/swarms/s1/schema"} {
		require.Equal(t, http.StatusForbidden, serve(h, userRequest(http.MethodPost, p, p1, url.Values{})).Code, p)
	}
	require.Equal(t, http.StatusForbidden, serve(h, userRequest(http.MethodHead, "/workflows", p1, nil)).Code)
}

func TestProjectCopies1225_EditingASharedWorkflowMakesAProjectCopy(t *testing.T) {
	root, h := copiesFixture(t)
	shared := readCfg(t, root, "workflows/edit-wf.md")
	form := url.Values{"displayName": {"Ana's flow"}, "stepPrompt_plan": {"Plan it carefully."},
		// Non-allowlisted fields a tampered form sends are discarded.
		"stepRole_plan": {"coder"}, "stepOnSuccess_plan": {"done"}, "stepTimeout_plan": {"1m"}}
	rec := serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p1", []string{"p1"}, form))
	require.Less(t, rec.Code, 400, rec.Body.String())

	copyText := readCfg(t, root, "workflows/p1-edit-wf.md")
	require.Contains(t, copyText, "owner_project: p1")
	require.Contains(t, copyText, "copied_from: edit-wf")
	require.Contains(t, copyText, "Plan it carefully.")
	require.Contains(t, copyText, "Ana's flow")
	require.Contains(t, copyText, "role: lead", "a discarded role change landed")
	require.Contains(t, copyText, "on_success: implement")
	require.Contains(t, copyText, "timeout: 15m")
	require.Contains(t, readCfg(t, root, "projects/p1.yaml"), "defaultWorkflowId: p1-edit-wf")
	require.Equal(t, shared, readCfg(t, root, "workflows/edit-wf.md"), "the shared workflow changed")
	require.Contains(t, readCfg(t, root, "projects/p2.yaml"), "defaultWorkflowId: edit-wf")

	// A second save edits the copy in place.
	rec = serve(h, userRequest(http.MethodPost, "/workflows/p1-edit-wf/edit?projectId=p1", []string{"p1"}, url.Values{"stepPrompt_plan": {"Second."}}))
	require.Less(t, rec.Code, 400, rec.Body.String())
	require.Contains(t, readCfg(t, root, "workflows/p1-edit-wf.md"), "Second.")
	defs, _ := filepath.Glob(filepath.Join(root, "workflows", "*.md"))
	require.Len(t, defs, 3, "a second copy was made")
}

func TestProjectCopies1225_Refusals(t *testing.T) {
	root, h := copiesFixture(t)
	before := readCfg(t, root, "projects/p1.yaml")
	for name, target := range map[string]string{
		"no projectId":        "/workflows/edit-wf/edit",
		"a project not mine":  "/workflows/edit-wf/edit?projectId=p2",
		"not used by project": "/workflows/other-wf/edit?projectId=p1",
	} {
		rec := serve(h, userRequest(http.MethodPost, target, []string{"p1"}, url.Values{"stepPrompt_plan": {"x"}}))
		require.GreaterOrEqual(t, rec.Code, 400, name)
	}
	rec := serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p1", []string{"p1"}, url.Values{"stepPrompt_plan": {"ok\n## New section"}}))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "## New section")
	require.Equal(t, before, readCfg(t, root, "projects/p1.yaml"))
	_, err := os.Stat(filepath.Join(root, "workflows", "p1-edit-wf.md"))
	require.True(t, os.IsNotExist(err), "a refused save left a copy")
}

func TestProjectCopies1225_EditingTheSharedSwarmMakesAProjectCopy(t *testing.T) {
	root, h := copiesFixture(t)
	shared := readCfg(t, root, "swarms/s1.md")
	form := url.Values{"rolePrompt_lead": {"Lead with care."}, "roleModel_lead": {"other-model"}, "roleAllowedTools_lead": {"run_shell"}}
	rec := serve(h, userRequest(http.MethodPost, "/swarms/s1/edit?projectId=p1", []string{"p1"}, form))
	require.Less(t, rec.Code, 400, rec.Body.String())
	copyText := readCfg(t, root, "swarms/p1-s1.md")
	require.Contains(t, copyText, "owner_project: p1")
	require.Contains(t, copyText, "Lead with care.")
	require.Contains(t, copyText, "model: test-model", "a discarded model change landed")
	require.NotContains(t, copyText, "run_shell", "a discarded tool grant landed")
	require.Contains(t, readCfg(t, root, "projects/p1.yaml"), "swarmId: p1-s1")
	require.Equal(t, shared, readCfg(t, root, "swarms/s1.md"))
	require.Contains(t, readCfg(t, root, "projects/p2.yaml"), "swarmId: s1")
}

// outcomeReloader answers every reload with outcome (and err), never loading.
type outcomeReloader struct {
	outcome config.ReloadOutcome
	err     error
	calls   int
}

func (s *outcomeReloader) Reload() error { s.calls++; return s.err }
func (s *outcomeReloader) TryReload(time.Duration) (config.ReloadOutcome, error) {
	s.calls++
	return s.outcome, s.err
}

func copiesServerWith(t *testing.T, root string, rl ConfigReloader, opts ...ServerOption) http.Handler {
	t.Helper()
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	return NewServer(append(opts, WithProjectRegistry(reg), WithConfigReloader(rl))...).Handler()
}

func TestProjectCopies1225_FailedOrHeldBackReloadIsUndone(t *testing.T) {
	for name, rl := range map[string]*outcomeReloader{
		"failed":    {outcome: config.ReloadFailed, err: errors.New("boom")},
		"held back": {outcome: config.ReloadBlocked},
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := copiesFixture(t)
			h := copiesServerWith(t, root, rl)
			project := readCfg(t, root, "projects/p1.yaml")
			rec := serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p1", []string{"p1"}, url.Values{"stepPrompt_plan": {"x"}}))
			require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "undone")
			require.Equal(t, project, readCfg(t, root, "projects/p1.yaml"))
			_, err := os.Stat(filepath.Join(root, "workflows", "p1-edit-wf.md"))
			require.True(t, os.IsNotExist(err), "the new copy was left behind")
			require.Equal(t, 2, rl.calls, "the undo is reloaded too")
			if name == "failed" {
				require.Contains(t, rec.Body.String(), "another reason")
			}
		})
	}
}

func TestProjectCopies1225_BackOff(t *testing.T) {
	root, h := copiesFixture(t)
	bad := url.Values{"stepPrompt_plan": {"# heading"}}
	for i := 0; i < userSaveMaxFailures; i++ {
		require.Equal(t, http.StatusBadRequest, serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p1", []string{"p1"}, bad)).Code)
	}
	// Another user of the same project is held back too; another project is not.
	require.Equal(t, http.StatusTooManyRequests, serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p1", []string{"p1", "p2"}, url.Values{"stepPrompt_plan": {"ok"}})).Code)
	rec := serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p2", []string{"p2"}, url.Values{"stepPrompt_plan": {"ok"}}))
	require.Less(t, rec.Code, 400, rec.Body.String())
	require.Contains(t, readCfg(t, root, "projects/p2.yaml"), "defaultWorkflowId: p2-edit-wf")
}

func TestProjectCopies1225_TakenOrInvalidPlainIdUsesTheHashedOne(t *testing.T) {
	root, _ := copiesFixture(t)
	// A shared workflow already holds p1's plain copy id; it must not be touched.
	raw := readCfg(t, root, "workflows/other-wf.md")
	require.NoError(t, os.WriteFile(filepath.Join(root, "workflows", "p1-edit-wf.md"),
		[]byte(strings.Replace(raw, "workflowId: other-wf", "workflowId: p1-edit-wf", 1)), 0o600))
	server, _ := workflowEditServer(t, root)
	h := server.Handler()
	taken := readCfg(t, root, "workflows/p1-edit-wf.md")
	rec := serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p1", []string{"p1"}, url.Values{"stepPrompt_plan": {"Mine."}}))
	require.Less(t, rec.Code, 400, rec.Body.String())
	hashed := copyCandidates("p1", "edit-wf")[1]
	require.Contains(t, readCfg(t, root, "workflows/"+hashed+".md"), "Mine.")
	require.Contains(t, readCfg(t, root, "projects/p1.yaml"), "defaultWorkflowId: "+hashed)
	require.Equal(t, taken, readCfg(t, root, "workflows/p1-edit-wf.md"))

	// A project id that cannot prefix a valid id goes straight to the hash.
	upper := copyCandidates("P_1", "edit-wf")
	require.Len(t, upper, 1)
	require.Regexp(t, `^copy-[0-9a-f]{16}$`, upper[0])
	require.Len(t, copyCandidates(strings.Repeat("a", 30), "edit-wf"), 1)
	// The copy pattern is the one both editors enforce.
	require.Equal(t, workflowIDPattern.String(), copyIDPattern.String())
	require.Equal(t, swarmIDPattern.String(), copyIDPattern.String())
}

func TestProjectCopies1225_OwnStepsAreRepointedAndSharedStepsRefuse(t *testing.T) {
	root, _ := copiesFixture(t)
	raw := readCfg(t, root, "workflows/other-wf.md")
	step := "  hop:\n    type: agent\n    role: lead\n    prompt: hop\n    delegated_workflow: edit-wf\n    on_success: done\n    on_fail: failed\n"
	owned := strings.Replace(strings.Replace(raw, "workflowId: other-wf", "workflowId: p1-own\nowner_project: p1\ncopied_from: other-wf", 1),
		"on_success: done\n    on_fail: failed\n    timeout: 60m\n", "on_success: hop\n    on_fail: failed\n    timeout: 60m\n"+step, 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, "workflows", "p1-own.md"), []byte(owned), 0o600))
	shared := strings.Replace(owned, "workflowId: p1-own\nowner_project: p1\ncopied_from: other-wf", "workflowId: outer", 1)
	require.NoError(t, os.WriteFile(filepath.Join(root, "workflows", "outer.md"), []byte(shared), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects", "p1.yaml"), []byte("projectId: p1\nswarmId: s1\ndefaultWorkflowId: p1-own\nadaptiveCandidateWorkflows: [edit-wf]\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects", "p2.yaml"), []byte("projectId: p2\nswarmId: s1\ndefaultWorkflowId: outer\nadaptiveCandidateWorkflows: [edit-wf]\n"), 0o600))
	server, _ := workflowEditServer(t, root)
	h := server.Handler()

	rec := serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p1", []string{"p1"}, url.Values{"stepPrompt_plan": {"Mine."}}))
	require.Less(t, rec.Code, 400, rec.Body.String())
	require.Contains(t, readCfg(t, root, "workflows/p1-own.md"), "delegated_workflow: p1-edit-wf")
	require.Contains(t, readCfg(t, root, "projects/p1.yaml"), "adaptiveCandidateWorkflows: [p1-edit-wf]")

	rec = serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p2", []string{"p2"}, url.Values{"stepPrompt_plan": {"Mine."}}))
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), "outer")
}
