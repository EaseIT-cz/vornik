package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/conversation/a2a"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1745 (audit #1697), on the production router with real keys: a
// second key of one workflow neither reads nor redirects the pushes of the
// first key's task; an operator and the replacement of a rotated key do.
func TestA2ATaskBelongsToItsCaller_1745(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	keys := sqlite.NewAPIKeyRepository(db.DB)
	tasks := sqlite.NewTaskRepository(db.DB)
	mint := func(name string) (*persistence.APIKey, string) {
		raw, err := apikey.Generate("expert")
		require.NoError(t, err)
		return &persistence.APIKey{ID: persistence.GenerateID("akey"), ProjectID: "expert", Name: name, CreatedBy: "static",
			KeyHash: apikey.Hash(raw), KeyPrefix: apikey.DisplayPrefix(raw), CreatedAt: time.Now().UTC(),
			AllowedWorkflows: []string{"qa"}}, raw
	}
	first, firstRaw := mint("first")
	second, secondRaw := mint("second")
	require.NoError(t, keys.Create(ctx, first))
	require.NoError(t, keys.Create(ctx, second))
	wf := "qa"
	require.NoError(t, tasks.Create(ctx, &persistence.Task{ID: "task_1745", ProjectID: "expert", WorkflowID: &wf,
		Status: persistence.TaskStatusRunning, CreationSource: persistence.TaskCreationSourceA2A, CreatedByAPIKeyID: &first.ID,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}))

	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"expert": {ID: "expert", DefaultWorkflowID: "qa"}})
	registry.SeedWorkflowsForTest(reg, map[string]*registry.Workflow{"qa": {ID: "qa", Entrypoint: "s",
		Steps: map[string]registry.WorkflowStep{"s": {Type: "agent", Role: "r"}}, A2A: registry.WorkflowA2A{Publish: true}}})
	a2a.WireSSE(&a2a.SSEDeps{Tasks: tasks})
	t.Cleanup(func() { a2a.WireSSE(nil) })
	pushes := sqlite.NewA2APushConfigRepository(db.DB)
	const adminKey = "sk-vornik-admin-1745-0123456789abcdef"
	srv := NewServer(
		WithTaskRepository(tasks), WithAPIKeyRepository(keys),
		WithAdminConfig(config.AdminConfig{Enabled: true, AllowedKeys: []string{adminKey}}),
		WithA2AHandler(&a2a.Handler{Registry: reg, PushConfigStore: pushes, Logger: zerolog.Nop()}),
	)
	srv.logger = zerolog.Nop()
	cfg := &config.Config{}
	cfg.API.AuthEnabled = true
	cfg.API.APIKeys = []string{adminKey}
	cfg.Admin = config.AdminConfig{Enabled: true, AllowedKeys: []string{adminKey}}
	h := NewRouter(srv, cfg).Handler()
	set := func(raw, url string) int {
		req := httptest.NewRequest(http.MethodPost, "/a2a/v1/agents/expert/qa/tasks/task_1745/pushNotificationConfig",
			strings.NewReader(`{"url":"`+url+`"}`))
		req.Header.Set("Authorization", "Bearer "+raw)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	stored := func() string {
		c, err := pushes.Get(ctx, "task_1745")
		require.NoError(t, err)
		return c.URL
	}
	require.Equal(t, http.StatusOK, set(firstRaw, "https://first.example/hook"), "the key that created the task")
	require.Equal(t, http.StatusNotFound, set(secondRaw, "https://second.example/hook"), "another key of the workflow")
	require.Equal(t, "https://first.example/hook", stored())
	require.Equal(t, http.StatusOK, set(adminKey, "https://operator.example/hook"), "an operator")

	// A rotation moves the key's tasks to the new key (GitHub #1193), so the
	// caller keeps its running task.
	fresh, freshRaw := mint("first")
	require.NoError(t, persistence.CreateRotatedKey(ctx, keys, fresh, first.ID))
	require.Equal(t, http.StatusOK, set(freshRaw, "https://rotated.example/hook"), "the replacement of a rotated key")
	require.Equal(t, "https://rotated.example/hook", stored())
}
