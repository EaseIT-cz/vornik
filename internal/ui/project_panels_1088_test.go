package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1088 (found at production, 2026-12-11): the project page ran its
// slow panels one after another inside the request, so a cold page took 3 to
// 7 s and could take as long as all the panels' timeouts together. Design 13,
// "The change (2026-12-12, GitHub #1088)": the page renders first and the
// slow panels load from their own fragment endpoints after it.
//
// The stubs below block until their context ends, standing in for a cold,
// stalled database. A production stall cannot be reproduced in CI.

type blockingPreviewer struct{}

func (blockingPreviewer) Preview(ctx context.Context, _ string) (RetentionPreviewCounts, error) {
	<-ctx.Done()
	return RetentionPreviewCounts{}, ctx.Err()
}

type blockingExecRepo struct {
	persistence.ExecutionRepository
}

func (blockingExecRepo) GetRoleQuality(ctx context.Context, _ string, _ time.Duration) (map[string]*persistence.RoleQuality, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type blockingUsageRepo struct {
	persistence.TaskLLMUsageRepository
}

func (blockingUsageRepo) SumCostByProject(ctx context.Context, _ string, _, _ time.Time) (float64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}

func (blockingUsageRepo) List(ctx context.Context, _ persistence.TaskLLMUsageFilter) ([]*persistence.TaskLLMUsage, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (blockingUsageRepo) AggregateByRoleModel(ctx context.Context, _, _ time.Time, _ int, _ string) ([]persistence.RoleModelSpend, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type blockingOutcomeRepo struct {
	persistence.ExecutionStepOutcomeRepository
}

func (blockingOutcomeRepo) List(ctx context.Context, _ persistence.ExecutionStepOutcomeFilter) ([]*persistence.ExecutionStepOutcome, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (blockingOutcomeRepo) CountByRoleModelOutcome(ctx context.Context, _ string, _, _ time.Time, _ string) ([]persistence.RoleModelOutcomeCount, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// stalledPanelsServer is the swarm-edit fixture (project p1, swarm
// edit-swarm) with every deferred panel's loader stalled.
func stalledPanelsServer(t *testing.T) *Server {
	t.Helper()
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.retentionPreviewer = blockingPreviewer{}
	srv.execRepo = blockingExecRepo{}
	srv.llmUsageRepo = blockingUsageRepo{}
	srv.outcomeRepo = blockingOutcomeRepo{}
	return srv
}

var deferredPanels1088 = []string{"spend", "hallucination", "drift", "retention-preview", "swarm"}

func TestProjectDetail_RendersWithinBudgetWhilePanelsStall_1088(t *testing.T) {
	srv := stalledPanelsServer(t)
	// The deferred panels are split between the overview and the settings
	// page (#1089, proposal 1); each page must render within budget.
	var body string
	for _, path := range []string{"/projects/p1", "/projects/p1/settings"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		start := time.Now()
		srv.ProjectDetail(rec, req)
		elapsed := time.Since(start)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Lessf(t, elapsed, time.Second, "%s waited on a stalled panel loader", path)
		body += rec.Body.String()
	}
	for _, name := range deferredPanels1088 {
		url := "/ui/projects/p1/panels/" + name
		assert.Containsf(t, body, `hx-get="`+url, "panel %s has no placeholder", name)
		assert.Containsf(t, body, `href="`+url+`"`, "panel %s has no no-JS link", name)
	}
	assert.Equal(t, len(deferredPanels1088), strings.Count(body, "data-panel-placeholder"),
		"one placeholder per deferred panel (trading is absent: p1 has no broker)")
}

func TestProjectPanel_StalledLoaderAnswers200WithErrorLine_1088(t *testing.T) {
	srv := stalledPanelsServer(t)
	srv.panelTimeout = 50 * time.Millisecond
	for _, name := range deferredPanels1088 {
		req := httptest.NewRequest(http.MethodGet, "/projects/p1/panels/"+name, nil)
		rec := httptest.NewRecorder()
		srv.ProjectPanel(rec, req, "p1", name)
		require.Equalf(t, http.StatusOK, rec.Code, "panel %s", name)
		assert.Containsf(t, rec.Body.String(), "Could not load", "panel %s shows no error line", name)
		assertNoTriggerOnRoot(t, name, rec.Body.String())
	}
}

func TestProjectPanel_AnsweringLoaderRendersThePanel_1088(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.retentionPreviewer = fixedPreviewer{counts: RetentionPreviewCounts{Tasks: 42}}
	req := httptest.NewRequest(http.MethodGet, "/projects/p1/panels/retention-preview", nil)
	rec := httptest.NewRecorder()
	srv.ProjectPanel(rec, req, "p1", "retention-preview")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Retention preview")
	assert.Contains(t, body, "42")
	assert.NotContains(t, body, "Could not load")
	assertNoTriggerOnRoot(t, "retention-preview", body)
}

func TestProjectPanel_UnknownPanelAndProjectAre404_1088(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	for _, tc := range []struct{ project, panel string }{{"p1", "nope"}, {"missing", "spend"}} {
		rec := httptest.NewRecorder()
		srv.ProjectPanel(rec, httptest.NewRequest(http.MethodGet, "/projects/"+tc.project+"/panels/"+tc.panel, nil), tc.project, tc.panel)
		assert.Equalf(t, http.StatusNotFound, rec.Code, "%s/%s", tc.project, tc.panel)
	}
}

// The scope gate runs in projectRouter before any /projects/{id}/... handler;
// the panel endpoints are routed through it (design 13 says "403"; the gate
// answers 404, which the design is amended to say).
func TestProjectPanel_RoutedThroughTheProjectScopeGate_1088(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	for _, name := range deferredPanels1088 {
		req := scopedReq(http.MethodGet, "/projects/p1/panels/"+name, "some-other-project", "")
		rec := httptest.NewRecorder()
		srv.projectRouter(rec, req)
		// The gate answers 404, so a key scoped elsewhere cannot tell the project exists.
		assert.Equalf(t, http.StatusNotFound, rec.Code, "panel %s served to a key scoped to another project", name)
		assert.NotContainsf(t, rec.Body.String(), "data-panel", "panel %s rendered for a key scoped elsewhere", name)
	}
}

// The spend export keeps its URL and its rows after spend leaves the page.
func TestProjectDetail_SpendExportStillServesRows_1088(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	now := time.Now().UTC()
	srv.llmUsageRepo = rowsUsageRepo{rows: []*persistence.TaskLLMUsage{
		{Role: "coder", Model: "m1", CostUSD: 0.5, RecordedAt: now},
		{Role: "reviewer", Model: "m2", CostUSD: 2.0, RecordedAt: now},
	}}
	for _, tc := range []struct{ query, first string }{
		{"format=csv", "reviewer"},                // default: cost, descending
		{"format=csv&sort=cost&dir=asc", "coder"}, // the page's sort carries over
	} {
		rec := httptest.NewRecorder()
		srv.ProjectDetail(rec, httptest.NewRequest(http.MethodGet, "/projects/p1?"+tc.query, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
		require.Lenf(t, lines, 3, "%s: %s", tc.query, rec.Body.String())
		assert.Equal(t, "role,model,cost_usd,last_seen", strings.TrimSpace(lines[0]))
		assert.Truef(t, strings.HasPrefix(lines[1], tc.first+","), "%s: first row %q", tc.query, lines[1])
	}
}

type rowsUsageRepo struct {
	persistence.TaskLLMUsageRepository
	rows []*persistence.TaskLLMUsage
}

func (rowsUsageRepo) SumCostByProject(context.Context, string, time.Time, time.Time) (float64, error) {
	return 2.5, nil
}

func (r rowsUsageRepo) List(context.Context, persistence.TaskLLMUsageFilter) ([]*persistence.TaskLLMUsage, error) {
	return r.rows, nil
}

type fixedPreviewer struct{ counts RetentionPreviewCounts }

func (f fixedPreviewer) Preview(context.Context, string) (RetentionPreviewCounts, error) {
	return f.counts, nil
}

var rootTag = regexp.MustCompile(`^\s*<[a-zA-Z]+[^>]*>`)

// assertNoTriggerOnRoot checks the fragment's root element carries no
// hx-trigger, so swapping it in cannot fire another load.
func assertNoTriggerOnRoot(t *testing.T, name, body string) {
	t.Helper()
	root := rootTag.FindString(body)
	require.NotEmptyf(t, root, "panel %s: no root element", name)
	assert.NotContainsf(t, root, "hx-trigger", "panel %s: the fragment root would load again", name)
	assert.NotContainsf(t, root, "data-panel-placeholder", "panel %s: the fragment is still a placeholder", name)
}

// A trading project (one with a broker) shows the trading placeholder, and a
// broker that never answers ends in the panel's error line within its bound.
func TestProjectPanel_TradingWithAStalledBroker_1088(t *testing.T) {
	broker := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(broker.Close)
	root := writeSwarmFixture(t)
	p1 := filepath.Join(root, "projects", "p1.yaml")
	raw, err := os.ReadFile(p1)
	require.NoError(t, err)
	raw = append(raw, []byte("mcp:\n  servers:\n    - name: broker\n      transport: sse\n      url: "+broker.URL+"\n")...)
	require.NoError(t, os.WriteFile(p1, raw, 0o644))
	srv, _ := swarmEditServer(t, root)

	rec := httptest.NewRecorder()
	srv.ProjectDetail(rec, httptest.NewRequest(http.MethodGet, "/projects/p1", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `hx-get="/ui/projects/p1/panels/trading"`)

	srv.panelTimeout = 50 * time.Millisecond
	rec = httptest.NewRecorder()
	start := time.Now()
	srv.ProjectPanel(rec, httptest.NewRequest(http.MethodGet, "/projects/p1/panels/trading", nil), "p1", "trading")
	assert.Less(t, time.Since(start), 2*time.Second)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Could not load this panel (it took too long)")
	assertNoTriggerOnRoot(t, "trading", rec.Body.String())
}

func TestIsProjectPanelPath_1088(t *testing.T) {
	for path, want := range map[string]bool{
		"p1/panels/spend":             true,
		"p1/panels/":                  false,
		"/panels/spend":               false,
		"p1/panels/spend/x":           false,
		"p1/documents/panels/x":       false,
		"p1/config/panels":            false,
		"p1/panels/retention-preview": true,
	} {
		assert.Equalf(t, want, isProjectPanelPath(path), "%q", path)
	}
}

// A loader's error text never reaches the browser; the log keeps it.
func TestPanelErrorText_NoLoaderTextInTheBrowser_1088(t *testing.T) {
	assert.Equal(t, "it took too long", panelErrorText(context.DeadlineExceeded))
	assert.Equal(t, "a read failed", panelErrorText(errors.New(`pq: relation "secret_table" does not exist`)))
}
