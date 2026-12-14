package sqlite

import (
	"context"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// VerificationEvidenceRepository is the SQLite implementation of
// persistence.VerificationEvidenceRepository (GitHub #1062). It runs the
// same queries as the Postgres driver (persistence.VerificationEvidenceQueries).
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
		// sqliteTime is persistence.SQLiteTime, the one fixed-width layout
		// every writer of these columns uses, so the >= and ORDER BY on
		// text compare times correctly.
		rows, err := r.db.QueryContext(ctx, q.SQL, sqliteTime(since))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var v persistence.TaskVerdict
			var at sqlTime
			if err := rows.Scan(&v.TaskID, &v.ProjectID, &v.WorkflowID, &v.Verdict, &at); err != nil {
				_ = rows.Close()
				return nil, err
			}
			v.RecordedAt = at.Time
			v.Source = q.Source
			v.Verdict = persistence.MapTaskVerdict(q.Source, v.Verdict)
			out = append(out, v)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
