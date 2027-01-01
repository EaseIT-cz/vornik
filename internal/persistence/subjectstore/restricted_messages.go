package subjectstore

import (
	"context"
	"database/sql"
	"fmt"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// A restriction (Art 18) covers what the person wrote: their messages in tasks
// (GitHub #1464), their chat turns with the conversations, and the notes about them
// (GitHub #1484). Each gets a stored link, which every screen already looks for.
//
// see LLD § https://docs.vornik.io §4.33, §4.35

// AnyRestrictionSQL is true while any restriction is in force. The message and
// chat repositories return it from their INSERT, so a write costs no further query
// while there is none.
const AnyRestrictionSQL = persistence.AnyRestrictionSQL

// LinkWritten links a task message or a chat turn, just written in tx, to each
// restricted person who is its author; a turn with its conversation. The write
// fails with it: a record that could not be checked must not stay in use.
func LinkWritten(ctx context.Context, tx persistence.DBTX, d Dialect, table datasubject.LinkableTable, rowID string) error {
	r := New(nil, d).within(tx) // reads go through tx only
	subjects, err := r.strings(ctx, `SELECT subject_id FROM data_subject_restrictions WHERE lifted_at IS NULL ORDER BY subject_id`, nil)
	if err != nil {
		return fmt.Errorf("subjectstore: who is under a restriction: %w", err)
	}
	for _, subject := range subjects {
		if err := r.linkAuthored(ctx, tx, subject, writtenRow{table, rowID}); err != nil {
			return err
		}
	}
	return nil
}

// linkAuthored stores a link to each record the subject wrote, or to those of
// row only. An existing link stays as it is.
func (r *Repository) linkAuthored(ctx context.Context, tx persistence.DBTX, subjectID string, row writtenRow) error {
	links, err := r.within(tx).authored(ctx, subjectID, datasubject.SharedRow, row)
	if err != nil {
		return fmt.Errorf("subjectstore: link the records of a restricted person: %w", err)
	}
	for _, l := range links {
		if _, err := r.insertLinkIfAbsent(ctx, tx, subjectID, l); err != nil {
			return fmt.Errorf("subjectstore: link %s %s of a restricted person: %w", l.Table, l.RowID, err)
		}
	}
	return nil
}

// coverNewIdentity links the records written under an identity that was just
// recorded, when the person's restriction is in force.
func (r *Repository) coverNewIdentity(ctx context.Context, tx *sql.Tx, subjectID string) error {
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM data_subject_restrictions
		WHERE lifted_at IS NULL AND subject_id = $1)`, subjectID).Scan(&active); err != nil || !active {
		return r.d.mapErr(err)
	}
	return r.linkAuthored(ctx, tx, subjectID, writtenRow{})
}

// namesAccount: a link to such a row says which account is the person's.
func namesAccount(t datasubject.LinkableTable) bool {
	return t == datasubject.TableUsers || t == datasubject.TableUserIdentities
}
