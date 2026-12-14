package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// VerificationEvidenceRepository reads the verdicts Vornik already stores
// about a task's result (GitHub #1062, slice 1 of the verified-outcome
// learning design). Read-only. The SQL is shared with the SQLite driver
// (verificationEvidenceQueries), so the two cannot disagree on which row wins.
type VerificationEvidenceRepository struct {
	db DBTX
}

// NewVerificationEvidenceRepository constructs the repository over db.
func NewVerificationEvidenceRepository(db DBTX) *VerificationEvidenceRepository {
	return &VerificationEvidenceRepository{db: db}
}

// ListTaskVerdicts implements persistence.VerificationEvidenceRepository.
func (r *VerificationEvidenceRepository) ListTaskVerdicts(ctx context.Context, since time.Time) ([]persistence.TaskVerdict, error) {
	var out []persistence.TaskVerdict
	for _, q := range persistence.VerificationEvidenceQueries() {
		if strings.Count(q.SQL, "?") != 1 {
			return nil, fmt.Errorf("verification evidence query for %s must take exactly one parameter", q.Source)
		}
		rows, err := r.db.QueryContext(ctx, strings.Replace(q.SQL, "?", "$1", 1), since.UTC())
		if err != nil {
			return nil, mapDBError(err)
		}
		for rows.Next() {
			var v persistence.TaskVerdict
			if err := rows.Scan(&v.TaskID, &v.ProjectID, &v.WorkflowID, &v.Verdict, &v.RecordedAt); err != nil {
				_ = rows.Close()
				return nil, mapDBError(err)
			}
			v.Source = q.Source
			v.Verdict = persistence.MapTaskVerdict(q.Source, v.Verdict)
			out = append(out, v)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, mapDBError(err)
		}
	}
	return out, nil
}
