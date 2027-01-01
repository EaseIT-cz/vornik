package subjectstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"vornik.io/vornik/internal/datasubject"
	"vornik.io/vornik/internal/persistence"
)

// The name on a person's account (GitHub #1346; GDPR design, amendment
// 2026-12-25).

func accountOrigin(v originValues, _ bool) string {
	return "the name on your account, first taken from your sign-in" + since(v, "created_at")
}

// withAccounts adds the subject's accounts to their links: the account behind
// each linked sign-in, and each account id recorded as an identifier. Accounts
// come last, so an erasure meets them after the sign-ins.
func (r *Repository) withAccounts(ctx context.Context, subjectID string, links []datasubject.Link) ([]datasubject.Link, error) {
	var rest, accounts []datasubject.Link
	add := func(l datasubject.Link) {
		if !slices.ContainsFunc(accounts, func(a datasubject.Link) bool { return a.RowID == l.RowID }) {
			accounts = append(accounts, l)
		}
	}
	for _, l := range links {
		if l.Table == datasubject.TableUsers {
			add(l)
			continue
		}
		rest = append(rest, l)
	}
	for _, l := range rest {
		if l.Table != datasubject.TableUserIdentities {
			continue
		}
		var accountID string
		err := r.q().QueryRowContext(ctx, `SELECT user_id FROM user_identities WHERE id = $1`, l.RowID).Scan(&accountID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("subjectstore: account of sign-in %s: %w", l.RowID, err)
		}
		l.Table, l.RowID = datasubject.TableUsers, accountID
		add(l)
	}
	ids, err := r.ListIdentifiers(ctx, subjectID)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if id.Kind == datasubject.KindUserID {
			// An id that is no account is skipped by the collector, as any
			// row that does not exist.
			add(datasubject.Link{Table: datasubject.TableUsers, RowID: id.Value, Source: id.Source,
				Confidence: id.Confidence, Exclusivity: datasubject.ExclusiveRow})
		}
	}
	return append(rest, accounts...), nil
}

// countOtherSubjectsOnAccount counts the other subjects linked to a sign-in of
// the account.
func (r *Repository) countOtherSubjectsOnAccount(ctx context.Context, subjectID, accountID string) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT l.subject_id) FROM data_subject_links l
		JOIN user_identities i ON i.id = l.row_id
		WHERE l.table_name = $1 AND i.user_id = $2 AND l.subject_id <> $3`,
		string(datasubject.TableUserIdentities), accountID, subjectID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("subjectstore: other subjects on account %s: %w", accountID, err)
	}
	return n, nil
}

// accountSignIns lists the sign-ins that can still be used on the account.
func (r *Repository) accountSignIns(ctx context.Context, q persistence.DBTX, accountID string) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id FROM user_identities WHERE user_id = $1 AND revoked_at IS NULL ORDER BY id`, accountID)
	if err != nil {
		return nil, fmt.Errorf("subjectstore: sign-ins of account %s: %w", accountID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("subjectstore: sign-ins of account %s: %w", accountID, err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// forUpdate is the row lock on the driver that has one (Dialect.RowLocks).
func (r *Repository) forUpdate() string {
	if r.d.RowLocks {
		return " FOR UPDATE"
	}
	return ""
}

// lockAccountOfSignIn returns the account of a sign-in, "" when the sign-in is
// already gone. It locks the sign-in first and anonymiseAccount the account
// second, the order the sign-in refresh uses.
func (r *Repository) lockAccountOfSignIn(ctx context.Context, tx *sql.Tx, signInID string) (string, error) {
	var accountID string
	err := tx.QueryRowContext(ctx,
		`SELECT user_id FROM user_identities WHERE id = $1`+r.forUpdate(), signInID).Scan(&accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("subjectstore: account of sign-in %s: %w", signInID, err)
	}
	return accountID, nil
}

// AnonymiseAccount replaces the name on an account when no sign-in is left for
// it, and says what it did. Running it again gives the same answer.
func (r *Repository) AnonymiseAccount(ctx context.Context, accountID string) (datasubject.AccountNameOutcome, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return datasubject.AccountNameOutcome{}, fmt.Errorf("subjectstore: begin erasure of account name %s: %w", accountID, err)
	}
	defer func() { _ = tx.Rollback() }()
	out, err := r.anonymiseAccount(ctx, tx, accountID)
	if err != nil {
		return datasubject.AccountNameOutcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return datasubject.AccountNameOutcome{}, fmt.Errorf("subjectstore: commit erasure of account name %s: %w", accountID, err)
	}
	return out, nil
}

// anonymiseAccount locks the account before it counts the sign-ins, so two
// erasures, or an erasure and a new sign-in, cannot both miss the other.
func (r *Repository) anonymiseAccount(ctx context.Context, tx *sql.Tx, accountID string) (datasubject.AccountNameOutcome, error) {
	out := datasubject.AccountNameOutcome{AccountID: accountID}
	var id string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = $1`+r.forUpdate(), accountID).Scan(&id); err != nil {
		return out, fmt.Errorf("subjectstore: account %s: %w", accountID, r.d.mapErr(err))
	}
	left, err := r.accountSignIns(ctx, tx, accountID)
	if err != nil {
		return out, err
	}
	if out.SignInsLeft = len(left); out.SignInsLeft > 0 {
		return out, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name = $1 WHERE id = $2`,
		datasubject.ErasedAccountName, accountID); err != nil {
		return out, fmt.Errorf("subjectstore: replace the name of account %s: %w", accountID, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM data_subject_links WHERE table_name = $1 AND row_id = $2`,
		string(datasubject.TableUsers), accountID); err != nil {
		return out, fmt.Errorf("subjectstore: delete links for account %s: %w", accountID, err)
	}
	out.Replaced = true
	return out, nil
}

// ExportedColumns lists the columns the access report reads from a linkable
// table, for the guard over columns that hold a person's name.
func ExportedColumns(table string) []string {
	return slices.Clone(collectorSpecs[datasubject.LinkableTable(table)].contentCols)
}
