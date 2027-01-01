package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/skills"
)

// The two stores of knowledge skills (GitHub #1773; scan-history rule scoping
// design §17). They are reported and never rewritten: an approved body is bound
// to its hash, so a mask in place would break the approval.

// skillScan is one of the two stores.
type skillScan struct {
	table string
	// query selects id, version, maturity and the texts of columns, in order.
	query string
	// since is the column that --since compares.
	since string
	// columns are the texts that are stored, by their column names.
	columns []string
}

var skillScans = []skillScan{
	{
		table: "project_skills",
		query: `SELECT s.id, s.version, s.maturity, s.name, s.description, s.body, COALESCE(s.domain, ''), s.tags, s.roles,
			COALESCE(s.repo_scope, ''), COALESCE(s.author, ''), s.distinct_justification
			FROM project_skills s WHERE 1=1`,
		since:   "s.updated_at",
		columns: []string{"name", "description", "body", "domain", "tags", "roles", "repo_scope", "author", "distinct_justification"},
	},
	{
		// The project is the skill's. A version whose skill is gone has none,
		// and is read by a run over all projects.
		table: "project_skill_versions",
		query: `SELECT v.skill_id, v.version, 'archived', v.name, v.description, v.body
			FROM project_skill_versions v LEFT JOIN project_skills s ON s.id = v.skill_id WHERE 1=1`,
		since:   "v.archived_at",
		columns: []string{"name", "description", "body"},
	},
}

// skillWith is a skill with one text, so that SecretRefusal answers for that
// text alone.
func skillWith(column, text string) *persistence.Skill {
	switch column {
	case "name":
		return &persistence.Skill{Name: text}
	case "description":
		return &persistence.Skill{Description: text}
	case "body":
		return &persistence.Skill{Body: text}
	case "domain":
		return &persistence.Skill{Domain: text}
	case "tags":
		return &persistence.Skill{Tags: storedList(text)}
	case "roles":
		return &persistence.Skill{Roles: storedList(text)}
	case "repo_scope":
		return &persistence.Skill{RepoScope: text}
	case "author":
		return &persistence.Skill{Author: text}
	default:
		return &persistence.Skill{DistinctJustification: text}
	}
}

// storedList reads a JSON list; text that is none is scanned as it is.
func storedList(text string) []string {
	var out []string
	if json.Unmarshal([]byte(text), &out) != nil {
		return []string{text}
	}
	return out
}

// scanSkillsHistory reports the skills of one store that hold what
// skills.SecretRefusal refuses today: the skill's id, its version and the
// column, never the value.
func scanSkillsHistory(ctx context.Context, env scanEnv, store skillScan, detector secrets.Detector, project string, since time.Time, sel ruleSelection) (scanHistoryResult, error) {
	res := newTranscriptResult(false, sel, store.columns)
	res.ReportOnly = true

	q, args := store.query, []any{}
	if project != "" {
		args = append(args, project)
		q += fmt.Sprintf(" AND s.project_id = $%d", len(args))
	}
	if !since.IsZero() {
		args = append(args, env.bindTime(since))
		q += fmt.Sprintf(" AND %s >= $%d", store.since, len(args))
	}
	q += " ORDER BY 1, 2"

	rows, err := env.db.QueryContext(ctx, q, args...)
	if err != nil {
		return res, fmt.Errorf("query %s: %w", store.table, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, maturity string
		var version int
		texts := make([]string, len(store.columns))
		dest := []any{&id, &version, &maturity}
		for i := range texts {
			dest = append(dest, &texts[i])
		}
		if err := rows.Scan(dest...); err != nil {
			return res, fmt.Errorf("scan %s row: %w", store.table, err)
		}
		res.RowsScanned++
		env.progress.scanned(store.table, res.RowsScanned)
		matched := false
		for i, column := range store.columns {
			if !holdsValue(texts[i]) {
				continue
			}
			res.ExaminedByColumn[column]++
			_, byType := skills.SecretRefusal(detector, skillWith(column, texts[i]))
			if len(byType) == 0 {
				continue
			}
			matched = true
			res.MatchedByColumn[column]++
			addCounts(res.CountsByType, byType)
			res.Found = append(res.Found, fmt.Sprintf("skill %s version %d (%s), %s", id, version, maturity, column))
		}
		if matched {
			res.RowsMatched++
		}
	}
	return res, rows.Err()
}
