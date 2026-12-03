package subjectstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

var _ datasubject.ProfileRedactor = (*Repository)(nil)

// structuredCol is operator_profile.structured: JSONB on Postgres, a BLOB on
// SQLite, read and compared through its text form.
var structuredCol = transcriptCol{name: "structured", json: true}

// LoadProfile implements datasubject.ProfileRedactor (GitHub #990, GDPR
// design §4.28.7).
func (r *Repository) LoadProfile(ctx context.Context, operatorID string) (datasubject.ProfileRow, error) {
	row := datasubject.ProfileRow{OperatorID: operatorID}
	err := r.db.QueryRowContext(ctx, `SELECT notes, `+r.d.colText(structuredCol)+`
  FROM operator_profile WHERE operator_id = $1`, operatorID).Scan(&row.Notes, &row.Structured)
	if errors.Is(err, sql.ErrNoRows) {
		return row, persistence.ErrNotFound
	}
	return row, r.d.mapErr(err)
}

// ApplyProfile implements datasubject.ProfileRedactor: one statement guarded
// on the loaded rendering of notes and structured (both NOT NULL on both
// drivers). Only those two content columns are guarded; updated_at is set to
// now whatever it was (review 77dd F2). Every writer of structured stores
// valid JSON (the repository's Upsert coerces empty to {}), so its text form
// round-trips on SQLite as on Postgres (77dd F3).
func (r *Repository) ApplyProfile(ctx context.Context, prior datasubject.ProfileRow, notes, structured string) (bool, error) {
	res, err := r.db.ExecContext(ctx, fmt.Sprintf(`UPDATE operator_profile
   SET notes = $1, structured = %s, updated_at = $3
 WHERE operator_id = $4 AND notes = $5 AND %s = $6`, r.d.colParam(structuredCol, 2), r.d.colText(structuredCol)),
		notes, structured, r.clock(), prior.OperatorID, prior.Notes, prior.Structured)
	if err != nil {
		return false, r.d.mapErr(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}
