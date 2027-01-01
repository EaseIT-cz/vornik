package api

// GitHub #1780: a key whose workflow list was cleared could start every
// workflow and read no file, and a stored list that is not readable let the key
// start every workflow.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// rig1780 is the artifact fixture with its key in a real database.
type rig1780 struct {
	s    *Server
	repo *sqlite.APIKeyRepository
	id   string
	raw  string
	art  *persistence.Artifact
	// store writes the column as it is, nil for NULL.
	store func(list any)
}

func newRig1780(t *testing.T, change func(*persistence.APIKey)) rig1780 {
	t.Helper()
	db := sqlitetest.Memory(t)
	s, mem, raw, art, _, _ := artifactFixture(t, false)
	key := *mem.rows[0]
	if change != nil {
		change(&key)
	}
	repo := sqlite.NewAPIKeyRepository(db.DB)
	require.NoError(t, repo.Create(context.Background(), &key))
	s.apiKeyRepo = repo
	return rig1780{s: s, repo: repo, id: key.ID, raw: raw, art: art, store: func(list any) {
		t.Helper()
		_, err := db.ExecContext(context.Background(), `UPDATE api_keys SET allowed_workflows = ? WHERE id = ?`, list, key.ID)
		require.NoError(t, err)
	}}
}

// put sends what `vornikctl key update --set-workflows` sends.
func (r rig1780) put(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	r.s.UpdateAPIKeyAllowedWorkflows(rec, newAuthOffRequest(http.MethodPut,
		"/api/v1/projects/alpha/keys/"+r.id+"/workflows", strings.NewReader(body)), r.id)
	return rec
}

func TestClearedWorkflowList_ReadsItsFiles_1780(t *testing.T) {
	r := newRig1780(t, func(k *persistence.APIKey) { k.AllowedWorkflows = []string{"wf-beta"} })
	_, refused := artifactRead(t, r.s, r.raw)
	require.True(t, refused, "SECURITY: limited to wf-beta, it read a file of wf-alpha")

	rec := r.put(t, `{"allowed_workflows":[]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"allowed_workflows":[]`, "the answer keeps its form")
	out, refused := artifactRead(t, r.s, r.raw)
	require.False(t, refused, "a cleared list means every workflow, files included: %v", out)

	r.art.ProjectID = "beta"
	_, refused = artifactRead(t, r.s, r.raw)
	require.True(t, refused, "SECURITY: it read another project's file")
	r.art.ProjectID = "alpha"

	rec = r.put(t, `{"allowed_workflows":["wf-beta"]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	_, refused = artifactRead(t, r.s, r.raw)
	require.True(t, refused, "SECURITY: limited again, it read a file of wf-alpha")
}

// A list stored as [] before this change is not widened: it reads files only
// after an operator clears it again.
func TestStoredEmptyWorkflowList_IsNotWidened_1780(t *testing.T) {
	r := newRig1780(t, nil)
	r.store("[]")
	_, refused := artifactRead(t, r.s, r.raw)
	require.True(t, refused, "SECURITY: a stored [] was widened without an operator's act")
	rec := r.put(t, `{"allowed_workflows":[]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	out, refused := artifactRead(t, r.s, r.raw)
	require.False(t, refused, "%v", out)
}

func TestUnreadableWorkflowList_AllowsNothing_1780(t *testing.T) {
	r := newRig1780(t, nil)
	r.store(nil)
	_, refused := callTool(t, r.s, r.raw, "status", map[string]any{"task_id": "task"})
	require.False(t, refused, "the fixture's key works before the list is damaged")

	r.store(`["wf-beta"`)
	for tool, args := range map[string]map[string]any{
		"delegate":       {"workflow": "wf-alpha", "prompt": "x"},
		"status":         {"task_id": "task"},
		"result":         {"task_id": "task"},
		"cancel":         {"task_id": "task"},
		"list_artifacts": {"task_id": "task", "execution_id": "run"},
		"read_artifact":  {"task_id": "task", "execution_id": "run", "artifact_id": "art"},
	} {
		text, refused := callTool(t, r.s, r.raw, tool, args)
		require.True(t, refused, "SECURITY: %s with an unreadable list: %s", tool, text)
	}
}

// The grant refuses a workflow list for an agent admin key; so does the update.
// Clearing one that was set before stays possible.
func TestAgentAdminKey_TakesNoWorkflowList_1780(t *testing.T) {
	r := newRig1780(t, func(k *persistence.APIKey) { k.AgentAdmin, k.AgentNamespace = true, "ns" })
	r.store(`["wf-beta"]`)
	rec := r.put(t, `{"allowed_workflows":["wf-alpha"]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	row, err := r.repo.GetByID(context.Background(), r.id)
	require.NoError(t, err)
	require.Equal(t, []string{"wf-beta"}, row.AllowedWorkflows, "a refused update changes nothing")

	rec = r.put(t, `{"allowed_workflows":[]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	row, err = r.repo.GetByID(context.Background(), r.id)
	require.NoError(t, err)
	require.Nil(t, row.AllowedWorkflows)
}
