package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/taskcreate"
)

// GitHub #1401, found by the journey TestTwoPeople: the project settings form
// and the form for a new task offered the ids of the workflows and swarms that
// only another project uses or owns, and such an id often names that project.
// A person or a key limited to p1 is offered what p1 uses, what nobody uses and
// what ships with Vornik; a caller without a limit still sees all.
func TestFormOptions_1401_LeaveOutOtherProjectsDefinitions(t *testing.T) {
	root := writeWorkflowFixture(t)
	write := func(rel, content string) {
		require.NoError(t, os.WriteFile(filepath.Join(root, rel), []byte(content), 0o600))
	}
	clone := func(kind, from, to string, front ...string) {
		raw := readCfg(t, root, kind+"/"+from+".md")
		write(kind+"/"+to+".md", strings.Replace(raw, "Id: "+from, "Id: "+to+strings.Join(front, ""), 1))
	}
	for _, id := range []string{"free-wf", "p3-used-wf", "shipped-wf", "gone-wf"} {
		clone("workflows", "edit-wf", id)
	}
	clone("workflows", "edit-wf", "p3-owned-wf", "\nowner_project: p3")
	clone("swarms", "s1", "free-swarm")
	clone("swarms", "s1", "p3-swarm")
	clone("swarms", "s1", "shipped-swarm")
	write("projects/p3.yaml", "projectId: p3\nswarmId: p3-swarm\ndefaultWorkflowId: p3-used-wf\nadaptiveCandidateWorkflows: [shipped-wf, gone-wf]\n")
	write("projects/p4.yaml", "projectId: p4\nswarmId: shipped-swarm\ndefaultWorkflowId: shipped-wf\n")
	// The installer's baseline: what ships now, and what an earlier version shipped.
	for _, kind := range []string{"workflows", "swarms"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, ".templates", kind), 0o755))
	}
	write(".templates/workflows/shipped-wf.md", "as shipped")
	write(".templates/swarms/shipped-swarm.md", "as shipped")
	write(".templates/.removed", "workflows/gone-wf.md\tr1\t2026-09-01T00:00:00Z\n")
	server, reloader := workflowEditServer(t, root)
	server.taskCreator = taskcreate.New(taskcreate.WithTaskRepository(&mocks.MockTaskRepository{}), taskcreate.WithProjectRegistry(reloader.reg))
	h := server.Handler()

	plain := func(path string, scope ...string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if scope != nil {
			r = r.WithContext(api.ContextWithProjectScope(r.Context(), scope...))
		}
		return r
	}
	forms := map[string][2][]string{ // offered to p1, and only to others
		"/projects/p1/config/form": {{"edit-wf", "free-wf", "shipped-wf", "gone-wf", "s1", "free-swarm", "shipped-swarm"}, {"p3-used-wf", "p3-owned-wf", "p3-swarm"}},
		"/projects/p1/tasks/new":   {{"edit-wf", "free-wf", "shipped-wf", "gone-wf"}, {"p3-used-wf", "p3-owned-wf"}},
	}
	for path, want := range forms {
		option := func(id string) string { return `<option value="` + id + `"` }
		for who, r := range map[string]*http.Request{
			"a member of p1": userRequest(http.MethodGet, path, []string{"p1"}, nil),
			"a key of p1":    plain(path, "p1"),
		} {
			rec := serve(h, r)
			require.Equal(t, http.StatusOK, rec.Code, "%s %s: %s", who, path, rec.Body.String())
			for _, id := range want[0] {
				require.Contains(t, rec.Body.String(), option(id), "%s %s", who, path)
			}
			for _, id := range want[1] {
				require.NotContains(t, rec.Body.String(), id, "%s %s", who, path)
			}
		}
		all := serve(h, plain(path)).Body.String()
		for _, id := range append(want[0], want[1]...) {
			require.Contains(t, all, option(id), "a caller without a limit, %s", path)
		}
	}

	// A submit is not judged by the list: a workflow that nobody owns is judged
	// as before, one that another project owns is refused.
	submit := func(id, prompt string) *httptest.ResponseRecorder {
		return serve(h, userRequest(http.MethodPost, "/projects/p1/tasks/new", []string{"p1"},
			url.Values{"prompt": {prompt}, "workflowId": {id}, "taskType": {"research"}}))
	}
	for _, id := range []string{"shipped-wf", "gone-wf", "p3-used-wf", "edit-wf"} {
		require.Equal(t, http.StatusSeeOther, submit(id, "hello").Code, id)
	}
	require.Equal(t, http.StatusBadRequest, submit("p3-owned-wf", "hello").Code)
	// A form that comes back with an error still holds the choice.
	back := submit("p3-used-wf", "")
	require.Equal(t, http.StatusBadRequest, back.Code)
	require.Contains(t, back.Body.String(), `<option value="p3-used-wf" selected>`)
	require.NotContains(t, submit("p3-owned-wf", "").Body.String(), `<option value="p3-owned-wf"`)

	// Without a baseline nobody knows what ships: what has no owner is shared.
	require.NoError(t, os.RemoveAll(filepath.Join(root, ".templates")))
	for path, want := range forms {
		body := serve(h, userRequest(http.MethodGet, path, []string{"p1"}, nil)).Body.String()
		for _, id := range append(want[0], "p3-used-wf") {
			require.Contains(t, body, `<option value="`+id+`"`, path)
		}
		require.NotContains(t, body, "p3-owned-wf", path)
	}
}

// What a project uses now is in its own forms, also when others use it and it
// does not ship, so that a settings form saved unchanged changes neither (GitHub #1401).
func TestFormOptions_1401_ProjectKeepsWhatItUses(t *testing.T) {
	root := writeWorkflowFixture(t)
	require.NoError(t, os.MkdirAll(filepath.Join(root, ".templates/workflows"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".templates/workflows/other.md"), []byte("as shipped"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects/p3.yaml"), []byte("projectId: p3\nswarmId: s1\ndefaultWorkflowId: edit-wf\n"), 0o600))
	server, _ := workflowEditServer(t, root)
	h := server.Handler()
	for _, scope := range [][]string{{"p1"}, nil} {
		r := httptest.NewRequest(http.MethodGet, "/projects/p1/config/form", nil)
		if scope != nil {
			r = r.WithContext(api.ContextWithProjectScope(r.Context(), scope...))
		}
		body := serve(h, r).Body.String()
		require.Contains(t, body, `<option value="edit-wf" selected>`)
		require.Contains(t, body, `<option value="s1" selected>`)
	}
	body := serve(h, userRequest(http.MethodGet, "/projects/p1/tasks/new", []string{"p1"}, nil)).Body.String()
	require.Contains(t, body, `<option value="edit-wf" selected>`)

	// Post the form back as the page sent it.
	limited := api.ContextWithProjectScope(t.Context(), "p1")
	page := serve(h, httptest.NewRequest(http.MethodGet, "/projects/p1/config/form", nil).WithContext(limited)).Body.String()
	form := url.Values{}
	for _, name := range []string{"swarmId", "defaultWorkflowId"} {
		_, sel, _ := strings.Cut(page, `<select name="`+name+`"`)
		sel, _, _ = strings.Cut(sel, "</select>")
		_, value, found := strings.Cut(sel, " selected>")
		require.True(t, found, name)
		value, _, _ = strings.Cut(value, "<")
		form.Set(name, value)
	}
	form.Set("displayName", "P1")
	rec := httptest.NewRecorder()
	server.ProjectConfigFormSave(rec, postForm(form), "p1")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	saved := readCfg(t, root, "projects/p1.yaml")
	require.Contains(t, saved, "swarmId: s1")
	require.Contains(t, saved, "defaultWorkflowId: edit-wf")
}
