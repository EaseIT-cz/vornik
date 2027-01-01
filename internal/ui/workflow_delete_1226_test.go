package ui

import (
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

	"vornik.io/vornik/internal/config"
)

// GitHub #1226 (found at review): the delete counted only defaultWorkflowId,
// so a workflow a project named elsewhere, or a step called, was deleted and
// the next run failed.
func TestWorkflowDelete1226_EveryUseRefuses(t *testing.T) {
	root := writeWorkflowFixture(t)
	raw, err := os.ReadFile(filepath.Join(root, "workflows", "edit-wf.md"))
	require.NoError(t, err)
	copyAs := func(id, text string) {
		require.NoError(t, os.WriteFile(filepath.Join(root, "workflows", id+".md"),
			[]byte(strings.Replace(text, "workflowId: edit-wf", "workflowId: "+id, 1)), 0o600))
	}
	for _, id := range []string{"ci-wf", "hook-wf", "called-wf", "free-wf"} {
		copyAs(id, string(raw))
	}
	copyAs("caller-wf", strings.Replace(string(raw), "    type: agent\n    role: lead\n", "    type: agent\n    role: lead\n    delegated_workflow: called-wf\n", 1))
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects", "p2.yaml"), []byte(`projectId: p2
swarmId: s1
defaultWorkflowId: edit-wf
github_app:
  ci_workflow_id: ci-wf
webhooks:
  sources:
    - name: orders
      workflow_id: hook-wf
      secret: test-only
`), 0o600))
	server, _ := workflowEditServer(t, root)
	for id, want := range map[string]string{
		"ci-wf":     "project p2 (github_app.ci_workflow_id)",
		"hook-wf":   "project p2 (webhooks.sources[orders].workflow_id)",
		"called-wf": "workflow caller-wf",
	} {
		require.NotNil(t, server.projectReg.GetWorkflow(id), "the fixture did not load %s", id)
		rec := httptest.NewRecorder()
		server.WorkflowDelete(rec, httptest.NewRequest(http.MethodPost, "/workflows/"+id+"/delete", nil), id)
		require.Equal(t, http.StatusConflict, rec.Code, id)
		require.Contains(t, rec.Body.String(), want)
		require.FileExists(t, filepath.Join(root, "workflows", id+".md"))
	}
	rec := httptest.NewRecorder()
	server.WorkflowDelete(rec, httptest.NewRequest(http.MethodPost, "/workflows/free-wf/delete", nil), "free-wf")
	require.Less(t, rec.Code, 400, rec.Body.String())
	require.NoFileExists(t, filepath.Join(root, "workflows", "free-wf.md"))
}

// breakingReloader1231 runs onFirst at the first reload, and fails it.
type breakingReloader1231 struct {
	onFirst func()
	calls   int
}

func (b *breakingReloader1231) Reload() error { return errors.New("boom") }
func (b *breakingReloader1231) TryReload(time.Duration) (config.ReloadOutcome, error) {
	if b.calls++; b.calls == 1 {
		b.onFirst()
	}
	return config.ReloadFailed, errors.New("boom")
}

// GitHub #1231 item 4 (found at review): an undo that could not restore a
// file was audited as "rolled_back".
func TestProjectCopies1231_AFailedUndoIsAuditedAsFailed(t *testing.T) {
	root, _ := copiesFixture(t)
	audit := &stubAdminAuditRepo{}
	project := filepath.Join(root, "projects", "p1.yaml")
	// The reload fails, and by then the project file cannot be replaced: a
	// directory stands in its place.
	rl := &breakingReloader1231{onFirst: func() {
		require.NoError(t, os.Remove(project))
		require.NoError(t, os.MkdirAll(filepath.Join(project, "x"), 0o700))
	}}
	h := copiesServerWith(t, root, rl, WithAdminAuditRepository(audit))
	rec := serve(h, userRequest(http.MethodPost, "/workflows/edit-wf/edit?projectId=p1", []string{"p1"}, url.Values{"stepPrompt_plan": {"x"}}))
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "restoring some files failed")
	require.Len(t, audit.rows, 1)
	require.Contains(t, audit.rows[0].After, "rollback_failed")
	require.Equal(t, 2, rl.calls, "what is left on disk is loaded")
}
