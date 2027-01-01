//go:build integration
// +build integration

package integration_test

// GitHub #1318 (found at: review, 2026-12-24). Regression test at: the companion
// MCP delegate call, through the production adapter and Searcher on the real
// pgvector database: the level a client observes. Without a reranker a hybrid
// score is at most 2/61, and the hint asks for 0.7, so no delegation carries one.
// That stays the default; memory.recall_hint_without_reranker turns the hint on.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/service"
	"vornik.io/vornik/internal/taskcreate"
)

func hintRegistry1318(t *testing.T, project string) *registry.Registry {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"swarms/s.md":     "---\nswarmId: s\nroles:\n  - name: worker\n    runtime:\n      image: test-image\n---\n",
		"workflows/wf.md": "---\nworkflowId: wf\nentrypoint: run\nsteps:\n  run:\n    type: agent\n    prompt: work\n    role: worker\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n",
		"projects/p.yaml": "projectId: " + project + "\ndisplayName: P\nswarmId: s\ndefaultWorkflowId: wf\ndefaultPriority: 50\n",
	} {
		path := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	return reg
}

func TestIntegration_DelegateHintWithoutReranker_1318(t *testing.T) {
	h := newGH368Harness(t)
	t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM tasks WHERE project_id = $1`, h.project) })

	// Every text gets the same vector, so in the vector search each note is as
	// near to an unrelated prompt as to a related one: the score cannot tell.
	vec := make([]float32, 1024)
	vec[0] = 1
	embedder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"index": 0, "embedding": vec}}})
	}))
	t.Cleanup(embedder.Close)
	cfg := memory.DefaultConfig()
	cfg.Enabled, cfg.EmbeddingEndpoint, cfg.EmbeddingModel, cfg.EmbeddingDimension = true, embedder.URL+"/v1", "test", 1024
	mgr, err := memory.New(cfg, h.db, zerolog.Nop())
	require.NoError(t, err)

	reg := hintRegistry1318(t, h.project)
	tasks := postgres.NewTaskRepository(h.db)
	serve := func(hintWithoutReranker bool) *api.Server {
		return api.NewServer(
			api.WithAPIKeyRepository(postgres.NewAPIKeyRepository(h.db)),
			api.WithTaskRepository(tasks),
			api.WithProjectRegistry(reg),
			api.WithTaskCreator(taskcreate.New(taskcreate.WithTaskRepository(tasks), taskcreate.WithProjectRegistry(reg))),
			api.WithMemoryCompanionAdapter(service.NewMemoryCompanionAdapterForTesting(
				mgr.Searcher, memory.NewPipeline(memory.NewIndexer(cfg, mgr.Repository(), nil, zerolog.Nop()), memory.PipelineConfig{}), mgr.Repository(), 0)),
			api.WithRecallHintWithoutReranker(hintWithoutReranker),
		)
	}

	note := h.chunk(t, "failover", "", "Clustering: two daemons elect a leader, and on failover the second daemon takes the lease.")
	_, err = h.db.ExecContext(context.Background(), `UPDATE project_memory_chunks SET embedding = $1::vector WHERE id = $2`,
		strings.ReplaceAll(fmt.Sprint(vec), " ", ","), note)
	require.NoError(t, err)

	question := map[string]any{"workflow": "wf", "prompt": "Research cluster leader failover between two daemons"}
	h.srv = serve(false)
	off := h.call(t, "delegate", question)
	require.NotEmpty(t, off["task_id"])
	require.NotContains(t, off, "recall_hint", "the default must give no hint for a fused score")

	h.srv = serve(true)
	related := h.call(t, "delegate", question)
	hint, _ := related["recall_hint"].(map[string]any)
	require.NotNil(t, hint, "a note that answers the prompt gave no hint: %v", related)
	hits, _ := hint["hits"].([]any)
	require.Len(t, hits, 1)
	require.Equal(t, note, hits[0].(map[string]any)["chunk_id"])

	// "second" is in both, so the note is first in both searches: the same score.
	unrelated := h.call(t, "delegate", map[string]any{"workflow": "wf", "prompt": "Compare mortgage offers from the second bank for a house"})
	require.NotEmpty(t, unrelated["task_id"])
	require.NotContains(t, unrelated, "recall_hint", "an unrelated note was offered as a strong hit")
}
