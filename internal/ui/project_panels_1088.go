package ui

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/budget"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// The project page renders first and loads its slow panels after it, each
// from its own fragment endpoint (GitHub #1088; design 13, "The change
// (2026-12-12, GitHub #1088)"). The page passes PanelMode "page", so each
// panel template renders its placeholder; the fragment passes "fragment" and
// the panel's data, or its error line.
const (
	panelModePage     = "page"
	panelModeFragment = "fragment"
)

// Each deferred panel's loader bound in its fragment endpoint.
const (
	panelSpendTimeout     = 5 * time.Second
	panelDriftTimeout     = 5 * time.Second
	panelRetentionTimeout = 4 * time.Second
	panelRoleTimeout      = 5 * time.Second
	// Hallucination's two queries carry their own 5 s bounds; trading its
	// broker fetch's 3 s. Their fragment bound covers both with margin.
	panelHallucinationTimeout = 11 * time.Second
	panelTradingTimeout       = tradingCapsFetchTimeout + time.Second
)

// projectRenderBudget is the page's render budget; a slower render is
// logged so the budget is observable.
const projectRenderBudget = time.Second

func (s *Server) panelBound(own time.Duration) time.Duration {
	if s.panelTimeout > 0 {
		return s.panelTimeout
	}
	return own
}

// ProjectPanel serves one deferred panel of the project page. A loader that
// fails or runs out of time answers 200 with the panel's error line, so the
// placeholder is always replaced.
func (s *Server) ProjectPanel(w http.ResponseWriter, r *http.Request, projectID, name string) {
	var project *registry.Project
	if s.projectReg != nil {
		project = s.projectReg.GetProject(projectID)
	}
	if project == nil {
		http.NotFound(w, r)
		return
	}
	data := s.projectPanelBase(r, project)
	data.PanelMode = panelModeFragment
	var err error
	switch name {
	case "spend":
		err = s.withBound(r, panelSpendTimeout, func(ctx context.Context) error {
			var lerr error
			data.Spend, lerr = s.loadProjectSpend(ctx, project, data.SpendSort, data.SpendDir)
			return lerr
		})
	case "hallucination":
		err = s.withBound(r, panelHallucinationTimeout, func(ctx context.Context) error {
			data.Hallucination = s.computeHallucinationSummary(ctx, projectID, project)
			return nil
		})
	case "drift":
		err = s.withBound(r, panelDriftTimeout, func(ctx context.Context) error {
			var lerr error
			data.Drift, data.DriftRegressionCount, data.DriftImprovementCount, lerr = s.loadProjectDrift(ctx, projectID)
			return lerr
		})
	case "retention-preview":
		err = s.withBound(r, panelRetentionTimeout, func(ctx context.Context) error {
			if s.retentionPreviewer == nil {
				return nil
			}
			preview, lerr := s.retentionPreviewer.Preview(ctx, projectID)
			if lerr != nil {
				return lerr
			}
			data.RetentionPreview, data.RetentionPreviewAvailable = preview, true
			return nil
		})
	case "trading":
		err = s.withBound(r, panelTradingTimeout, func(ctx context.Context) error {
			data.Trading = s.buildTradingPanel(ctx, project)
			return nil
		})
	case "swarm":
		if data.Swarm == nil {
			http.NotFound(w, r)
			return
		}
		err = s.withBound(r, panelRoleTimeout, func(ctx context.Context) error {
			if s.execRepo == nil {
				return nil
			}
			rq, lerr := s.execRepo.GetRoleQuality(ctx, projectID, 30*24*time.Hour)
			data.RoleQuality = rq
			return lerr
		})
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.logger.Warn().Err(err).Str("project_id", projectID).Str("panel", name).Msg("project panel: loader failed")
		data.PanelError = panelErrorText(err)
	}
	s.render(w, "projectPanel_"+name, data)
}

// withBound runs load under the panel's bound and reports a loader error,
// or the bound's expiry when the loader itself swallowed it.
func (s *Server) withBound(r *http.Request, own time.Duration, load func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(r.Context(), s.panelBound(own))
	defer cancel()
	if err := load(ctx); err != nil {
		return err
	}
	return ctx.Err()
}

// panelErrorText is the reason a panel shows to the browser: a fixed phrase,
// never the loader's error text, which stays in the daemon log.
func panelErrorText(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "it took too long"
	}
	return "a read failed"
}

// projectPanelBase is the registry data every panel template may read.
func (s *Server) projectPanelBase(r *http.Request, project *registry.Project) ProjectDetailData {
	spendSort, spendDir := sortParams(r, []string{"role", "model", "cost", "last"}, "cost", "desc")
	data := ProjectDetailData{
		Project:      project,
		SpendSort:    spendSort,
		SpendDir:     spendDir,
		SpendBaseURL: sortBaseURL(r),
		SpendQS:      spendQuery(r),
	}
	if s.projectReg != nil {
		data.Swarm = s.projectReg.GetSwarm(project.SwarmID)
	}
	data.Spend = projectBudgetCaps(project)
	return data
}

// spendQuery carries the page's spend sort into the spend fragment's URL, so
// the per-role table keeps its order; empty when the page has none.
func spendQuery(r *http.Request) string {
	q := url.Values{}
	for _, k := range []string{"sort", "dir"} {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	if len(q) == 0 {
		return ""
	}
	return "?" + q.Encode()
}

func projectBudgetCaps(project *registry.Project) ProjectSpendSummary {
	var sp ProjectSpendSummary
	if project != nil {
		sp.BudgetDailySoftUSD = project.Budget.DailySoftUSD
		sp.BudgetDailyHardUSD = project.Budget.DailyHardUSD
		sp.BudgetMonthlySoftUSD = project.Budget.MonthlySoftUSD
		sp.BudgetMonthlyHardUSD = project.Budget.MonthlyHardUSD
	}
	return sp
}

// loadProjectSpend is the spend panel's and the spend export's loader:
// 24h / 7d / 30d rolling and month-to-date totals, and the per-role 24h
// breakdown sorted by sortKey and dir. It returns the last read error; the
// summary holds what was read before it.
func (s *Server) loadProjectSpend(ctx context.Context, project *registry.Project, sortKey, dir string) (ProjectSpendSummary, error) {
	sp := projectBudgetCaps(project)
	if s.llmUsageRepo == nil {
		return sp, nil
	}
	projectID := project.ID
	now := time.Now().UTC()
	day := now.Add(-24 * time.Hour)
	var lastErr error
	for _, w := range []struct {
		since time.Time
		dst   *float64
	}{
		{day, &sp.Day24hUSD},
		{now.Add(-7 * 24 * time.Hour), &sp.Day7USD},
		{now.Add(-30 * 24 * time.Hour), &sp.Day30USD},
		{time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), &sp.MonthToDateUSD},
	} {
		total, err := s.llmUsageRepo.SumCostByProject(ctx, projectID, w.since, time.Time{})
		if err != nil {
			lastErr = err
			continue
		}
		*w.dst = total
	}
	// Per-role breakdown over the 24h window, grouped by (role, model).
	rows, err := s.llmUsageRepo.List(ctx, persistence.TaskLLMUsageFilter{
		ProjectID: &projectID,
		Since:     &day,
		PageSize:  5000,
	})
	if err != nil {
		return sp, err
	}
	agg := make(map[string]*RoleSpendRow)
	for _, row := range rows {
		key := row.Role + "\x00" + row.Model
		if _, ok := agg[key]; !ok {
			agg[key] = &RoleSpendRow{Role: displayRole(row.Role), Model: row.Model}
		}
		agg[key].CostUSD += row.CostUSD
		if row.RecordedAt.After(agg[key].LastSeen) {
			agg[key].LastSeen = row.RecordedAt
		}
		// "dispatcher" rows are chat overhead landing on this project;
		// everything else (workflow_step, and legacy rows with no source)
		// is task work.
		if row.Source == persistence.TaskLLMUsageSourceDispatcher {
			sp.DispatcherUSD24h += row.CostUSD
		} else {
			sp.WorkflowUSD24h += row.CostUSD
		}
	}
	if total := sp.WorkflowUSD24h + sp.DispatcherUSD24h; total > 0 {
		sp.DispatcherShareOfTotal = sp.DispatcherUSD24h / total
	}
	out := make([]RoleSpendRow, 0, len(agg))
	for _, v := range agg {
		out = append(out, *v)
	}
	sortBy(out, roleSpendColumns, sortKey, dir, "cost")
	sp.ByRole24h = out
	return sp, lastErr
}

// loadProjectDrift is the effective-cost drift panel's loader: one row per
// (role, model), regressions first by ratio, then no-baseline rows by spend.
func (s *Server) loadProjectDrift(ctx context.Context, projectID string) ([]DriftPanelRow, int, int, error) {
	if s.llmUsageRepo == nil || s.outcomeRepo == nil {
		return nil, 0, 0, nil
	}
	drift, err := budget.ComputeDrift(ctx, s.llmUsageRepo, s.outcomeRepo, projectID, budget.DefaultDriftConfig(), time.Now().UTC())
	if err != nil {
		return nil, 0, 0, err
	}
	rows := make([]DriftPanelRow, 0, len(drift))
	regressions, improvements := 0, 0
	for _, d := range drift {
		row := DriftPanelRow{
			Role:             d.Role,
			Model:            d.Model,
			CurrentSpendUSD:  d.CurrentSpendUSD,
			CurrentOks:       d.CurrentOks,
			CurrentUSDPerOk:  d.CurrentUSDPerOk,
			BaselineUSDPerOk: d.BaselineUSDPerOk,
			Ratio:            d.Ratio,
			HasBaseline:      d.HasBaseline,
		}
		if d.HasBaseline {
			row.Insight = driftInsight(d)
			if d.Ratio > 2.0 {
				regressions++
			} else if d.Ratio < 0.7 {
				improvements++
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].HasBaseline != rows[j].HasBaseline {
			return rows[i].HasBaseline
		}
		if rows[i].HasBaseline {
			return rows[i].Ratio > rows[j].Ratio
		}
		return rows[i].CurrentSpendUSD > rows[j].CurrentSpendUSD
	})
	return rows, regressions, improvements, nil
}

// writeSpendExport writes the per-role spend table as CSV or JSON.
func writeSpendExport(w http.ResponseWriter, format, projectID string, sp ProjectSpendSummary) {
	if format == "csv" {
		out := [][]string{{"role", "model", "cost_usd", "last_seen"}}
		for _, r := range sp.ByRole24h {
			out = append(out, []string{
				r.Role, r.Model,
				strconv.FormatFloat(r.CostUSD, 'f', 6, 64),
				r.LastSeen.UTC().Format(time.RFC3339),
			})
		}
		writeCSV(w, "spend-"+projectID+".csv", out)
		return
	}
	writeJSON(w, "spend-"+projectID+".json", map[string]any{
		"project_id":    projectID,
		"day_24h_usd":   sp.Day24hUSD,
		"day_7_usd":     sp.Day7USD,
		"day_30_usd":    sp.Day30USD,
		"month_to_date": sp.MonthToDateUSD,
		"by_role_24h":   sp.ByRole24h,
	})
}

// isProjectPanelPath matches exactly "{project}/panels/{name}" (the path
// below /projects/), so no other project subpage can shadow or be shadowed.
func isProjectPanelPath(path string) bool {
	parts := strings.Split(path, "/")
	return len(parts) == 3 && parts[0] != "" && parts[1] == "panels" && parts[2] != ""
}
