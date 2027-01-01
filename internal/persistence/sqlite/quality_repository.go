package sqlite

import (
	"context"
	"fmt"
	"math"
	"time"

	"vornik.io/vornik/internal/quality"
)

// QualityRepository is the SQLite twin of postgres.QualityRepository: the
// quality aggregates over the step outcomes and the usage ledger. Read-only.
// Until 2026-12-25 the daemon ran the Postgres queries here, and DISTINCT ON
// failed every 30 seconds (GitHub #1349). repotest.RunQualitySuite holds the
// two to the same answers.
type QualityRepository struct {
	db DBTX
}

// NewQualityRepository constructs a QualityRepository.
func NewQualityRepository(db DBTX) *QualityRepository {
	return &QualityRepository{db: db}
}

// canonicalSteps keeps one row per (execution, step): the latest that says how
// the step ended. The Postgres twin explains the rule (canonStepFilter). Its
// window is [?1, ?2); an empty ?2 leaves it open.
const canonicalSteps = `
	step_canon AS (
		SELECT execution_id, step_id, project_id, task_id, role, outcome FROM (
			SELECT o.*, ROW_NUMBER() OVER (
				PARTITION BY o.execution_id, o.step_id ORDER BY o.recorded_at DESC, o.id DESC) AS newest
			FROM execution_step_outcomes o
			WHERE o.recorded_at >= ?1 AND (?2 = '' OR o.recorded_at < ?2)
			  AND o.outcome NOT IN ('superseded', 'orphaned') AND (o.role <> '' OR NOT ?3)
		) WHERE newest = 1
	),
	step_usage AS (
		SELECT execution_id, step_id, SUM(prompt_tokens) AS pt
		FROM task_llm_usage
		WHERE execution_id IN (SELECT execution_id FROM step_canon)
		GROUP BY execution_id, step_id
	)`

// RoleQualityAggregates returns the per-(project, role) aggregates since since.
func (r *QualityRepository) RoleQualityAggregates(ctx context.Context, since time.Time) ([]quality.RoleAggregate, error) {
	return r.roles(ctx, since, "")
}

// RoleQualityAggregatesBetween is RoleQualityAggregates over [from, to).
func (r *QualityRepository) RoleQualityAggregatesBetween(ctx context.Context, from, to time.Time) ([]quality.RoleAggregate, error) {
	return r.roles(ctx, from, sqliteTime(to))
}

func (r *QualityRepository) roles(ctx context.Context, from time.Time, to string) ([]quality.RoleAggregate, error) {
	rows, err := r.db.QueryContext(ctx, `WITH `+canonicalSteps+`
		SELECT c.project_id, c.role, COUNT(*),
		       COUNT(*) FILTER (WHERE c.outcome = 'ok'),
		       COALESCE(SUM(u.pt) FILTER (WHERE c.outcome = 'ok'), 0)
		FROM step_canon c
		LEFT JOIN step_usage u ON u.execution_id = c.execution_id AND u.step_id = c.step_id
		GROUP BY c.project_id, c.role`, sqliteTime(from), to, true)
	if err != nil {
		return nil, fmt.Errorf("sqlite: role quality aggregates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []quality.RoleAggregate
	for rows.Next() {
		var a quality.RoleAggregate
		if err := rows.Scan(&a.ProjectID, &a.Role, &a.Total, &a.Passing, &a.PromptTokens); err != nil {
			return nil, fmt.Errorf("sqlite: scan role aggregate: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// TaskQualityAggregates returns the per-(project, workflow) aggregates of
// finished tasks since since.
func (r *QualityRepository) TaskQualityAggregates(ctx context.Context, since time.Time) ([]quality.TaskAggregate, error) {
	return r.tasks(ctx, since, "")
}

// TaskQualityAggregatesBetween is TaskQualityAggregates over [from, to).
func (r *QualityRepository) TaskQualityAggregatesBetween(ctx context.Context, from, to time.Time) ([]quality.TaskAggregate, error) {
	return r.tasks(ctx, from, sqliteTime(to))
}

func (r *QualityRepository) tasks(ctx context.Context, from time.Time, to string) ([]quality.TaskAggregate, error) {
	rows, err := r.db.QueryContext(ctx, `WITH `+canonicalSteps+`,
		task_roll AS (
			SELECT t.project_id, COALESCE(t.workflow_id, '') AS workflow_id,
			       t.status = 'COMPLETED' AND NOT MAX(c.outcome IN ('schema_violation', 'failed', 'refused')) AS passed,
			       COALESCE(SUM(u.pt), 0) AS pt
			FROM step_canon c
			JOIN tasks t ON t.id = c.task_id
			LEFT JOIN step_usage u ON u.execution_id = c.execution_id AND u.step_id = c.step_id
			WHERE t.status IN ('COMPLETED', 'FAILED', 'CANCELLED')
			GROUP BY t.project_id, t.workflow_id, c.task_id, t.status
		)
		SELECT project_id, workflow_id, COUNT(*),
		       COUNT(*) FILTER (WHERE passed),
		       COALESCE(SUM(pt) FILTER (WHERE passed), 0)
		FROM task_roll
		GROUP BY project_id, workflow_id`, sqliteTime(from), to, false)
	if err != nil {
		return nil, fmt.Errorf("sqlite: task quality aggregates: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []quality.TaskAggregate
	for rows.Next() {
		var a quality.TaskAggregate
		if err := rows.Scan(&a.ProjectID, &a.WorkflowID, &a.Total, &a.Passing, &a.PromptTokens); err != nil {
			return nil, fmt.Errorf("sqlite: scan task aggregate: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RolePercentiles returns the p95 and p99 of prompt tokens per step for each
// (swarm, role), over the steps of every project that shares the swarm.
// projectIDs[i] belongs to swarmIDs[i]; a step of another project is left out.
// SQLite has no percentile_disc, so the rank is taken here.
func (r *QualityRepository) RolePercentiles(ctx context.Context, since time.Time, projectIDs, swarmIDs []string) ([]quality.SwarmRolePercentile, error) {
	swarmOf := make(map[string]string, len(projectIDs))
	for i, p := range projectIDs {
		swarmOf[p] = swarmIDs[i]
	}
	rows, err := r.db.QueryContext(ctx, `WITH `+canonicalSteps+`
		SELECT c.project_id, c.role, COALESCE(u.pt, 0)
		FROM step_canon c
		LEFT JOIN step_usage u ON u.execution_id = c.execution_id AND u.step_id = c.step_id
		ORDER BY 3`, sqliteTime(since), "", true)
	if err != nil {
		return nil, fmt.Errorf("sqlite: role percentiles: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type key struct{ swarm, role string }
	tokens := map[key][]int64{} // ascending, by the ORDER BY
	for rows.Next() {
		var project, role string
		var pt int64
		if err := rows.Scan(&project, &role, &pt); err != nil {
			return nil, fmt.Errorf("sqlite: scan role percentile: %w", err)
		}
		if swarm, ok := swarmOf[project]; ok {
			k := key{swarm, role}
			tokens[k] = append(tokens[k], pt)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: role percentiles: %w", err)
	}
	var out []quality.SwarmRolePercentile
	for k, v := range tokens {
		// percentile_disc: the first value whose rank reaches the fraction.
		at := func(p float64) int64 { return v[int(math.Ceil(p*float64(len(v))))-1] }
		out = append(out, quality.SwarmRolePercentile{Swarm: k.swarm, Role: k.role, N: int64(len(v)), P95: at(0.95), P99: at(0.99)})
	}
	return out, nil
}
