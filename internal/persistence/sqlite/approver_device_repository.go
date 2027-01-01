package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/companionevents"
	"vornik.io/vornik/internal/persistence"
)

// ApproverDeviceRepository implements persistence.ApproverDeviceRepository
// over SQLite. It mirrors the Postgres implementation;
// repotest.RunApproverDeviceSuite keeps the two honest.
type ApproverDeviceRepository struct {
	db *sql.DB
	// afterCount runs inside RedeemPairing once the device count is read;
	// a test seam that makes the first-device race deterministic.
	afterCount func()
}

// NewApproverDeviceRepository wires the repository.
func NewApproverDeviceRepository(db *sql.DB) *ApproverDeviceRepository {
	return &ApproverDeviceRepository{db: db}
}

var _ persistence.ApproverDeviceRepository = (*ApproverDeviceRepository)(nil)

// SetRedeemHookForTest installs a function RedeemPairing calls right after it
// reads the device count. Production code never sets it.
func (r *ApproverDeviceRepository) SetRedeemHookForTest(fn func()) { r.afterCount = fn }

// CreatePairing implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) CreatePairing(ctx context.Context, p persistence.ApproverPairingRow) error {
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO approver_pairings (code_hash, label, created_at, expires_at)
		VALUES (?, ?, ?, ?)`, p.CodeHash, p.Label, sqliteTime(p.CreatedAt), sqliteTime(p.ExpiresAt))
	return err
}

// GetPairing implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) GetPairing(ctx context.Context, codeHash string, now time.Time) (*persistence.ApproverPairingRow, error) {
	var (
		p                persistence.ApproverPairingRow
		created, expires sqlTime
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT code_hash, label, created_at, expires_at FROM approver_pairings
		WHERE code_hash = ? AND redeemed_at IS NULL AND expires_at > ?`, codeHash, sqliteTime(now)).
		Scan(&p.CodeHash, &p.Label, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.CreatedAt, p.ExpiresAt = created.Time, expires.Time
	return &p, nil
}

// RedeemPairing implements persistence.ApproverDeviceRepository.
//
// Two things serialise it, and either alone suffices: the daemon's DSN begins
// read-write transactions IMMEDIATE (_txlock=immediate, sqlite.go), and the
// transaction's first statement is the UPDATE that consumes the code, which
// takes SQLite's single writer lock before the device count is read. A
// second redeemer therefore waits (busy_timeout) for the first to commit and
// counts the committed device. Keep the write first: it holds even on a
// handle opened without the DSN parameter (verified 2026-10-02 with the
// suite's deterministic race).
func (r *ApproverDeviceRepository) RedeemPairing(ctx context.Context, codeHash, claimHash string, d persistence.ApproverDeviceRow, req persistence.AgentApprovalRequestRow, now time.Time) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE approver_pairings SET redeemed_at = ?
		WHERE code_hash = ? AND redeemed_at IS NULL AND expires_at > ?`,
		sqliteTime(now), codeHash, sqliteTime(now))
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, persistence.ErrNotFound
	}
	var active int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approver_devices WHERE revoked_at IS NULL`).Scan(&active); err != nil {
		return false, err
	}
	if r.afterCount != nil {
		r.afterCount()
	}
	first := active == 0
	if first {
		if err := insertApproverDevice(ctx, tx, d); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE approver_pairings SET device_id = ? WHERE code_hash = ?`, d.ID, codeHash); err != nil {
			return false, err
		}
	} else {
		if err := insertApprovalRequest(ctx, tx, req); err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE approver_pairings SET claim_hash = ?, request_id = ? WHERE code_hash = ?`,
			claimHash, req.ID, codeHash); err != nil {
			return false, err
		}
	}
	return first, flushed(ctx, r.db, tx.Commit())
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}

func insertApproverDevice(ctx context.Context, x execer, d persistence.ApproverDeviceRow) error {
	_, err := x.ExecContext(ctx, `
		INSERT INTO approver_devices (id, label, token_hash, paired_at, paired_by, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		d.ID, d.Label, d.TokenHash, sqliteTime(d.PairedAt), d.PairedBy, sqliteTime(d.LastUsedAt))
	return err
}

func insertApprovalRequest(ctx context.Context, x execer, q persistence.AgentApprovalRequestRow) error {
	_, err := x.ExecContext(ctx, `
		INSERT INTO agent_approval_requests (id, namespace, kind, sentence, rendered, rendered_sha256, status, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		q.ID, q.Namespace, q.Kind, q.Sentence, string(q.Rendered), q.RenderedSHA256, q.Status,
		sqliteTime(q.CreatedAt), sqliteTime(q.ExpiresAt))
	return err
}

// GetPairingByClaim implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) GetPairingByClaim(ctx context.Context, claimHash string) (*persistence.ApproverPairingRow, error) {
	var (
		p                  persistence.ApproverPairingRow
		created, expires   sqlTime
		redeemed           sqlNullTime
		claim, req, device sql.NullString
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT code_hash, label, created_at, expires_at, redeemed_at, claim_hash, request_id, device_id
		FROM approver_pairings WHERE claim_hash = ?`, claimHash).
		Scan(&p.CodeHash, &p.Label, &created, &expires, &redeemed, &claim, &req, &device)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.CreatedAt, p.ExpiresAt = created.Time, expires.Time
	if redeemed.Valid {
		t := redeemed.Time
		p.RedeemedAt = &t
	}
	p.ClaimHash, p.RequestID, p.DeviceID = claim.String, req.String, device.String
	return &p, nil
}

// CompletePairing implements persistence.ApproverDeviceRepository. The
// device_id IS NULL predicate makes it run once even under concurrent polls.
func (r *ApproverDeviceRepository) CompletePairing(ctx context.Context, claimHash string, d persistence.ApproverDeviceRow) error {
	tx, err := r.db.BeginTx(ctx, nil) // the guarded UPDATE is the first statement, as in RedeemPairing
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE approver_pairings SET device_id = ? WHERE claim_hash = ? AND device_id IS NULL`, d.ID, claimHash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return persistence.ErrNotFound
	}
	if err := insertApproverDevice(ctx, tx, d); err != nil {
		return err
	}
	return flushed(ctx, r.db, tx.Commit())
}

// RemintEnrollmentToken implements persistence.ApproverDeviceRepository. One
// statement, so the guards and the swap are atomic.
func (r *ApproverDeviceRepository) RemintEnrollmentToken(ctx context.Context, claimHash, newHash string, notBefore time.Time) (*persistence.ApproverDeviceRow, error) {
	d, err := scanApproverDevice(r.db.QueryRowContext(ctx, `
		UPDATE approver_devices SET dead_token_hash = token_hash, dead_reason = 'confirmed', token_hash = ?
		WHERE id = (SELECT device_id FROM approver_pairings WHERE claim_hash = ? AND device_id IS NOT NULL)
		  AND revoked_at IS NULL AND paired_at >= ? AND last_used_at = paired_at
		  AND dead_token_hash IS NULL AND prev_token_hash IS NULL
		RETURNING `+approverDeviceCols, newHash, claimHash, sqliteTime(notBefore)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, flushCommits(ctx, r.db)
}

const approverDeviceCols = `id, label, token_hash, paired_at, paired_by, last_used_at, revoked_at,
	prev_token_hash, rotation_nonce, share_until, dead_token_hash, dead_reason, share_admitted, share_streak`

func scanApproverDevice(s interface{ Scan(...interface{}) error }) (persistence.ApproverDeviceRow, error) {
	var (
		d                         persistence.ApproverDeviceRow
		paired, used              sqlTime
		revoked, shareUntil       sqlNullTime
		prev, nonce, dead, reason sql.NullString
		admitted                  int
	)
	if err := s.Scan(&d.ID, &d.Label, &d.TokenHash, &paired, &d.PairedBy, &used, &revoked,
		&prev, &nonce, &shareUntil, &dead, &reason, &admitted, &d.ShareStreak); err != nil {
		return d, err
	}
	d.PairedAt, d.LastUsedAt = paired.Time, used.Time
	if revoked.Valid {
		t := revoked.Time
		d.RevokedAt = &t
	}
	if shareUntil.Valid {
		t := shareUntil.Time
		d.ShareUntil = &t
	}
	d.PrevTokenHash, d.RotationNonce, d.DeadTokenHash, d.DeadReason = prev.String, nonce.String, dead.String, reason.String
	d.ShareAdmitted = admitted != 0
	return d, nil
}

// GetDeviceByTokenHash implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) GetDeviceByTokenHash(ctx context.Context, tokenHash string) (*persistence.ApproverDeviceRow, error) {
	d, err := scanApproverDevice(r.db.QueryRowContext(ctx, `SELECT `+approverDeviceCols+` FROM approver_devices
		WHERE token_hash = ?1 OR prev_token_hash = ?1 OR dead_token_hash = ?1 LIMIT 1`, tokenHash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// ListDevices implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ListDevices(ctx context.Context) ([]persistence.ApproverDeviceRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+approverDeviceCols+` FROM approver_devices ORDER BY paired_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.ApproverDeviceRow
	for rows.Next() {
		d, err := scanApproverDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CountActiveDevices implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) CountActiveDevices(ctx context.Context) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM approver_devices WHERE revoked_at IS NULL`).Scan(&n)
	return n, err
}

// RotateToken implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) RotateToken(ctx context.Context, id, presentedHash, newHash, nonce string, shareUntil, now time.Time) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE approver_devices SET
			dead_token_hash = CASE WHEN prev_token_hash IS NOT NULL THEN prev_token_hash ELSE dead_token_hash END,
			dead_reason = CASE WHEN prev_token_hash IS NOT NULL THEN 'confirmed' ELSE dead_reason END,
			share_streak = CASE WHEN share_admitted <> 0 THEN share_streak ELSE 0 END,
			share_admitted = 0,
			prev_token_hash = ?, token_hash = ?, rotation_nonce = ?, share_until = ?, last_used_at = ?
		WHERE id = ? AND token_hash = ? AND revoked_at IS NULL`,
		presentedHash, newHash, nonce, sqliteTime(shareUntil), sqliteTime(now), id, presentedHash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return persistence.ErrNotFound
	}
	return flushCommits(ctx, r.db)
}

// AdmitShare implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) AdmitShare(ctx context.Context, id, nonce string) (int, bool, error) {
	var streak int
	err := r.db.QueryRowContext(ctx, `
		UPDATE approver_devices SET share_admitted = 1, share_streak = share_streak + 1
		WHERE id = ? AND rotation_nonce = ? AND share_admitted = 0
		RETURNING share_streak`, id, nonce).Scan(&streak)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return streak, true, nil
}

// ConfirmToken implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ConfirmToken(ctx context.Context, id, currentHash string) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE approver_devices SET dead_token_hash = prev_token_hash, dead_reason = 'confirmed',
			prev_token_hash = NULL, rotation_nonce = NULL, share_until = NULL
		WHERE id = ? AND token_hash = ? AND prev_token_hash IS NOT NULL`, id, currentHash); err != nil {
		return err
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE approver_devices SET dead_reason = 'confirmed'
		WHERE id = ? AND token_hash = ? AND prev_token_hash IS NULL AND dead_reason = 'expired'`, id, currentHash)
	return flushed(ctx, r.db, err)
}

// CloseShare implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) CloseShare(ctx context.Context, id, nonce string, until time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE approver_devices SET share_until = ?
		WHERE id = ? AND rotation_nonce = ? AND share_until > ?`, sqliteTime(until), id, nonce, sqliteTime(until))
	return flushed(ctx, r.db, err)
}

// ExpireShares implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ExpireShares(ctx context.Context, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE approver_devices SET dead_token_hash = prev_token_hash, dead_reason = 'expired',
			prev_token_hash = NULL, rotation_nonce = NULL, share_until = NULL
		WHERE prev_token_hash IS NOT NULL AND share_until <= ?`, sqliteTime(now))
	return err
}

// ResumeDevice implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ResumeDevice(ctx context.Context, codeHash, deadHash, newHash string, now time.Time) (*persistence.ApproverDeviceRow, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
		UPDATE approver_pairings SET redeemed_at = ?
		WHERE code_hash = ? AND redeemed_at IS NULL AND expires_at > ?`,
		sqliteTime(now), codeHash, sqliteTime(now))
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, persistence.ErrNotFound
	}
	d, err := scanApproverDevice(tx.QueryRowContext(ctx, `
		UPDATE approver_devices SET token_hash = ?, last_used_at = ?,
			prev_token_hash = NULL, rotation_nonce = NULL, share_until = NULL,
			dead_token_hash = NULL, dead_reason = NULL, share_admitted = 0, share_streak = 0
		WHERE dead_token_hash = ? AND dead_reason = 'expired' AND revoked_at IS NULL
		RETURNING `+approverDeviceCols, newHash, sqliteTime(now), deadHash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE approver_pairings SET device_id = ? WHERE code_hash = ?`, d.ID, codeHash); err != nil {
		return nil, err
	}
	if err := flushed(ctx, r.db, tx.Commit()); err != nil {
		return nil, err
	}
	return &d, nil
}

// TouchDevice implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) TouchDevice(ctx context.Context, id string, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE approver_devices SET last_used_at = ? WHERE id = ?`, sqliteTime(now), id)
	return err
}

// RevokeDevice implements persistence.ApproverDeviceRepository.
// It also deletes the device's Web Push subscription, in the same
// transaction (GitHub #163, design part 09 §9.3a B.3).
func (r *ApproverDeviceRepository) RevokeDevice(ctx context.Context, id string, now time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE approver_devices SET revoked_at = ?, prev_token_hash = NULL, rotation_nonce = NULL, share_until = NULL
		WHERE id = ? AND revoked_at IS NULL`, sqliteTime(now), id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM approver_push_subscriptions WHERE device_id = ?`, id); err != nil {
		return err
	}
	return flushed(ctx, r.db, tx.Commit())
}

// DeleteRevokedDevice implements persistence.ApproverDeviceRepository
// (design part 09 §9.2e, GitHub #489).
func (r *ApproverDeviceRepository) DeleteRevokedDevice(ctx context.Context, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM approver_push_subscriptions WHERE device_id = ? AND EXISTS (SELECT 1 FROM approver_devices WHERE id = ? AND revoked_at IS NOT NULL)`, id, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM approver_devices WHERE id = ? AND revoked_at IS NOT NULL`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 1 {
		return flushed(ctx, r.db, tx.Commit())
	}
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM approver_devices WHERE id = ?`, id).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return persistence.ErrNotFound
	} else if err != nil {
		return err
	}
	return persistence.ErrApproverDeviceLive
}

// CreateRequest implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) CreateRequest(ctx context.Context, q persistence.AgentApprovalRequestRow) error {
	return insertApprovalRequest(ctx, r.db, q)
}

const approvalRequestCols = `id, namespace, kind, sentence, rendered, rendered_sha256, status, created_at, expires_at, decided_at, decided_by_device, applied_at, apply_attempts, apply_error, decided_choice, withdrawn_by, withdraw_reason, dismissed_at, dismissed_by, retried_at, retried_by`

func scanApprovalRequest(s interface{ Scan(...interface{}) error }) (persistence.AgentApprovalRequestRow, error) {
	var (
		q                    persistence.AgentApprovalRequestRow
		rendered             string
		created, expires     sqlTime
		decided, applied     sqlNullTime
		by, applyErr, choice sql.NullString
		wBy, wReason         sql.NullString
		dismissed, retried   sqlNullTime
		dBy, rBy             sql.NullString
	)
	if err := s.Scan(&q.ID, &q.Namespace, &q.Kind, &q.Sentence, &rendered, &q.RenderedSHA256, &q.Status,
		&created, &expires, &decided, &by, &applied, &q.ApplyAttempts, &applyErr, &choice, &wBy, &wReason,
		&dismissed, &dBy, &retried, &rBy); err != nil {
		return q, err
	}
	q.DismissedBy, q.RetriedBy = dBy.String, rBy.String
	if dismissed.Valid {
		t := dismissed.Time
		q.DismissedAt = &t
	}
	if retried.Valid {
		t := retried.Time
		q.RetriedAt = &t
	}
	q.Rendered = []byte(rendered)
	q.CreatedAt, q.ExpiresAt, q.DecidedByDevice, q.ApplyError = created.Time, expires.Time, by.String, applyErr.String
	q.DecidedChoice = choice.String
	q.WithdrawnBy, q.WithdrawReason = wBy.String, wReason.String
	if decided.Valid {
		t := decided.Time
		q.DecidedAt = &t
	}
	if applied.Valid {
		t := applied.Time
		q.AppliedAt = &t
	}
	return q, nil
}

// GetRequest implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) GetRequest(ctx context.Context, id string) (*persistence.AgentApprovalRequestRow, error) {
	q, err := scanApprovalRequest(r.db.QueryRowContext(ctx, `SELECT `+approvalRequestCols+` FROM agent_approval_requests WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &q, nil
}

func (r *ApproverDeviceRepository) listRequests(ctx context.Context, where string, args ...interface{}) ([]persistence.AgentApprovalRequestRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+approvalRequestCols+` FROM agent_approval_requests WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []persistence.AgentApprovalRequestRow
	for rows.Next() {
		q, err := scanApprovalRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// WithdrawRequest implements persistence.ApproverDeviceRepository: one
// statement guarded on status = 'pending', the guard Decide and the expiry
// tick share, so exactly one of them transitions a row (design §9.2d,
// GitHub #264).
func (r *ApproverDeviceRepository) WithdrawRequest(ctx context.Context, id, by, reason string, now time.Time) error {
	reason, err := persistence.ValidWithdrawal(by, reason)
	if err != nil {
		return err
	}
	return approvalTransition(ctx, r.db, id, persistence.ApprovalWithdrawn, `
		UPDATE agent_approval_requests SET status = 'withdrawn', decided_at = ?, withdrawn_by = ?, withdraw_reason = ?
		WHERE id = ? AND status = 'pending' RETURNING namespace`, sqliteTime(now), by, reason, id)
}

// approvalTransition runs one guarded UPDATE ... RETURNING namespace and, when
// it changed the row, writes the request's companion event with state in the
// same transaction (GitHub #1115, event-subscriptions design section C.1). A
// statement that changed nothing writes nothing and answers
// ErrApprovalNoTransition.
func approvalTransition(ctx context.Context, db persistence.DBTX, id, state, query string, args ...any) error {
	return persistence.RunInTx(ctx, db, func(x persistence.DBTX) error {
		var ns string
		err := x.QueryRowContext(ctx, query, args...).Scan(&ns)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s", persistence.ErrApprovalNoTransition, id)
		}
		if err != nil {
			return err
		}
		return recordApprovalEvent(ctx, x, id, ns, state)
	})
}

// recordApprovalEvent writes one approval event on x, the transaction of the
// change. A request outside an agent namespace (a device enrollment) writes
// none: approval events are visible by namespace only (design section E), so
// no key could receive it.
func recordApprovalEvent(ctx context.Context, x persistence.DBTX, id, ns, state string) error {
	if !agentns.Valid(ns) {
		return nil
	}
	_, _, err := companionevents.Record(ctx, NewCompanionEventRepository(x), x,
		companionevents.Event{Kind: companionevents.KindApproval, SubjectID: id, State: state, Namespace: ns})
	return err
}

// ListPending implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ListPending(ctx context.Context, now time.Time) ([]persistence.AgentApprovalRequestRow, error) {
	return r.listRequests(ctx, `status = 'pending' AND expires_at > ? ORDER BY created_at DESC, id DESC`, sqliteTime(now))
}

// Decide implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) Decide(ctx context.Context, id, shownSHA256, deviceID string, approve bool, now time.Time) error {
	return r.DecideWithChoice(ctx, id, shownSHA256, deviceID, approve, "", now)
}

// DecideWithChoice implements persistence.ApproverDeviceRepository. An empty
// choice stores NULL.
func (r *ApproverDeviceRepository) DecideWithChoice(ctx context.Context, id, shownSHA256, deviceID string, approve bool, choice string, now time.Time) error {
	status := persistence.ApprovalRejected
	if approve {
		status = persistence.ApprovalApproved
	}
	return approvalTransition(ctx, r.db, id, status, `
		UPDATE agent_approval_requests SET status = ?, decided_at = ?, decided_by_device = ?, decided_choice = ?
		WHERE id = ? AND status = 'pending' AND rendered_sha256 = ? AND expires_at > ? RETURNING namespace`,
		status, sqliteTime(now), deviceID, sql.NullString{String: choice, Valid: choice != ""}, id, shownSHA256, sqliteTime(now))
}

// CreateRequestCapped implements persistence.ApproverDeviceRepository. The
// INSERT is the transaction's first statement, so it takes SQLite's writer
// lock before the counts are read (as RedeemPairing's code-consuming
// UPDATE does), and the counts include the row just inserted: over either
// cap the transaction rolls back and nothing is written.
func (r *ApproverDeviceRepository) CreateRequestCapped(ctx context.Context, q persistence.AgentApprovalRequestRow, c persistence.ApprovalCap, now time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := insertApprovalRequest(ctx, tx, q); err != nil {
		return err
	}
	var pending, recent int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM agent_approval_requests
		WHERE namespace = ? AND kind = ? AND status = 'pending' AND expires_at > ?`,
		q.Namespace, q.Kind, sqliteTime(now)).Scan(&pending); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM agent_approval_requests
		WHERE namespace = ? AND kind = ? AND created_at >= ?`,
		q.Namespace, q.Kind, sqliteTime(c.Since)).Scan(&recent); err != nil {
		return err
	}
	if r.afterCount != nil {
		r.afterCount()
	}
	// ">" and not ">=": the counts include the row just inserted, so a
	// filing is refused when it would make MaxPending+1. Postgres counts
	// before its insert and uses ">=" for the same limit. The shared
	// contract test (repotest approverCappedCreate) refuses the
	// MaxPending+1th filing and the MaxRecent+1th on both drivers.
	switch {
	case pending > c.MaxPending:
		return persistence.ErrApprovalCapPending
	case recent > c.MaxRecent:
		return persistence.ErrApprovalCapRecent
	}
	return tx.Commit()
}

// ClaimApply implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ClaimApply(ctx context.Context, id, holder string, until, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE agent_approval_requests
		SET apply_holder = ?, apply_lease_until = ?, apply_attempts = apply_attempts + 1
		WHERE id = ? AND status = 'approved' AND applied_at IS NULL
		  AND (apply_lease_until IS NULL OR apply_lease_until <= ? OR apply_holder = ?)`,
		holder, sqliteTime(until), id, sqliteTime(now), holder)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// MarkApplied implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) MarkApplied(ctx context.Context, id string, now time.Time) error {
	return ignoreNoTransition(approvalTransition(ctx, r.db, id, "applied",
		`UPDATE agent_approval_requests SET applied_at = ?, apply_holder = NULL, apply_lease_until = NULL WHERE id = ? AND applied_at IS NULL RETURNING namespace`,
		sqliteTime(now), id))
}

// ignoreNoTransition keeps MarkApplied and MarkApplyFailed idempotent: a
// request already marked is not an error, and writes no second event.
func ignoreNoTransition(err error) error {
	if errors.Is(err, persistence.ErrApprovalNoTransition) {
		return nil
	}
	return err
}

// MarkApplyFailed implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) MarkApplyFailed(ctx context.Context, id, reason string, now time.Time) error {
	return ignoreNoTransition(approvalTransition(ctx, r.db, id, "apply_failed",
		`UPDATE agent_approval_requests SET applied_at = ?, apply_error = ?, apply_holder = NULL, apply_lease_until = NULL WHERE id = ? AND applied_at IS NULL RETURNING namespace`,
		sqliteTime(now), reason, id))
}

// ListApprovedUnapplied implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ListApprovedUnapplied(ctx context.Context) ([]persistence.AgentApprovalRequestRow, error) {
	return r.listRequests(ctx, `status = 'approved' AND applied_at IS NULL ORDER BY decided_at, id`)
}

// ListApplyFailedSince implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ListApplyFailedSince(ctx context.Context, since time.Time, limit int) ([]persistence.AgentApprovalRequestRow, error) {
	return r.listRequests(ctx, `status = 'approved' AND created_at >= ? AND applied_at IS NOT NULL AND applied_at >= ?
		AND apply_error IS NOT NULL AND apply_error <> '' AND dismissed_at IS NULL ORDER BY applied_at DESC, id DESC LIMIT ?`,
		sqliteTime(since.Add(-persistence.ApplyFailedCreatedSlack)), sqliteTime(since), limit)
}

// ListRecentByNamespace implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ListRecentByNamespace(ctx context.Context, namespace string, since time.Time) ([]persistence.AgentApprovalRequestRow, error) {
	return r.listRequests(ctx, `namespace = ? AND created_at >= ? ORDER BY created_at DESC, id DESC`, namespace, sqliteTime(since))
}

// ExpirePending implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ExpirePending(ctx context.Context, now time.Time) (int, error) {
	rows, err := r.ExpirePendingRows(ctx, now)
	return len(rows), err
}

// ExpirePendingRows implements persistence.ApproverDeviceRepository: one
// UPDATE ... RETURNING, so a row is reported by exactly the pass that
// expired it, then one expired event per row in the same transaction
// (GitHub #1115, design section C.1).
func (r *ApproverDeviceRepository) ExpirePendingRows(ctx context.Context, now time.Time) ([]persistence.AgentApprovalRequestRow, error) {
	// Bounded batches, each its own transaction (GitHub #1150 C4-F5).
	var all []persistence.AgentApprovalRequestRow
	for {
		batch, err := r.expirePendingBatch(ctx, now, persistence.ExpireBatchSize)
		all = append(all, batch...)
		if err != nil {
			return all, err
		}
		if len(batch) < persistence.ExpireBatchSize {
			return all, nil
		}
	}
}

// expirePendingBatch expires at most limit pending requests past their
// expiry, oldest first, and writes their events, in one transaction.
func (r *ApproverDeviceRepository) expirePendingBatch(ctx context.Context, now time.Time, limit int) ([]persistence.AgentApprovalRequestRow, error) {
	var out []persistence.AgentApprovalRequestRow
	err := persistence.RunInTx(ctx, r.db, func(x persistence.DBTX) error {
		out = nil
		rows, err := x.QueryContext(ctx, `UPDATE agent_approval_requests SET status = 'expired'
			WHERE id IN (SELECT id FROM agent_approval_requests WHERE status = 'pending' AND expires_at <= ?
				ORDER BY expires_at, id LIMIT ?)
			AND status = 'pending' RETURNING `+approvalRequestCols, sqliteTime(now), limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			q, err := scanApprovalRequest(rows)
			if err != nil {
				_ = rows.Close()
				return err
			}
			out = append(out, q)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, q := range out {
			if err := recordApprovalEvent(ctx, x, q.ID, q.Namespace, persistence.ApprovalExpired); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DismissApplyFailed implements persistence.ApproverDeviceRepository (GitHub #806).
func (r *ApproverDeviceRepository) DismissApplyFailed(ctx context.Context, id, actor string, now time.Time) error {
	res, err := r.db.ExecContext(ctx, `UPDATE agent_approval_requests SET dismissed_at = ?, dismissed_by = ?
		WHERE id = ? AND status = 'approved' AND applied_at IS NOT NULL AND apply_error IS NOT NULL AND apply_error <> ''
		AND dismissed_at IS NULL`, sqliteTime(now), actor, id)
	if err != nil {
		return err
	}
	return r.dismissOutcome(ctx, res, id)
}

func (r *ApproverDeviceRepository) dismissOutcome(ctx context.Context, res sql.Result, id string) error {
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	q, err := r.GetRequest(ctx, id)
	if err != nil {
		return persistence.ErrApprovalNoTransition
	}
	if q.DismissedAt != nil {
		return nil // already dismissed: the first dismissal stands
	}
	return persistence.ErrApprovalNoTransition
}

// ResetForRetry implements persistence.ApproverDeviceRepository (GitHub #806).
func (r *ApproverDeviceRepository) ResetForRetry(ctx context.Context, id, reasonPrefix, actor string, now time.Time) error {
	res, err := r.db.ExecContext(ctx, `UPDATE agent_approval_requests SET applied_at = NULL, apply_error = NULL,
		apply_holder = NULL, apply_lease_until = NULL, apply_attempts = 0, retried_at = ?, retried_by = ?
		WHERE id = ? AND status = 'approved' AND applied_at IS NOT NULL AND dismissed_at IS NULL
		AND substr(apply_error, 1, ?) = ? AND expires_at > ? AND (apply_lease_until IS NULL OR apply_lease_until < ?)`,
		sqliteTime(now), actor, id, len(reasonPrefix), reasonPrefix, sqliteTime(now), sqliteTime(now))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		if err != nil {
			return err
		}
		return persistence.ErrApprovalNoTransition
	}
	return nil
}

// AckNotice implements persistence.ApproverDeviceRepository (GitHub #806).
func (r *ApproverDeviceRepository) AckNotice(ctx context.Context, key, actor string, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO approver_notice_acks (notice_key, acked_at, acked_by) VALUES (?, ?, ?)
		ON CONFLICT (notice_key) DO NOTHING`, key, sqliteTime(now), actor)
	return err
}

// ListNoticeAcks implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) ListNoticeAcks(ctx context.Context) (map[string]bool, error) {
	return listNoticeAcks(ctx, r.db)
}

// PruneNoticeAcks implements persistence.ApproverDeviceRepository.
func (r *ApproverDeviceRepository) PruneNoticeAcks(ctx context.Context, live []string) error {
	if len(live) == 0 {
		_, err := r.db.ExecContext(ctx, `DELETE FROM approver_notice_acks`)
		return err
	}
	args := make([]interface{}, len(live))
	marks := make([]string, len(live))
	for i, k := range live {
		args[i], marks[i] = k, "?"
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM approver_notice_acks WHERE notice_key NOT IN (`+strings.Join(marks, ",")+`)`, args...)
	return err
}

func listNoticeAcks(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT notice_key FROM approver_notice_acks`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}
