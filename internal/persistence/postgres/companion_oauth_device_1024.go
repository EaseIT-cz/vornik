package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1024 (LLD 25 F4.1 A): device authorizations (RFC 8628). Device and
// user codes are stored as hashes; a device code is decided once and claimed
// once, each by one conditional update. key_id is NULL until approval, so
// the foreign key to api_keys holds for a pending code.

const oauthDeviceCols = `id, device_code_hash, user_code_hash, client_id, resource, family_id, status, COALESCE(key_id, ''), user_id,
	interval_seconds, last_polled_at, expires_at, created_at, decided_at, consumed_at`

// CreateOAuthDeviceCode stores a new device authorization.
func (r *CompanionOAuthRepository) CreateOAuthDeviceCode(ctx context.Context, d persistence.OAuthDeviceCode) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO companion_oauth_device_codes
		(id, device_code_hash, user_code_hash, client_id, resource, family_id, status, key_id, user_id, interval_seconds, expires_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), $9, $10, $11, $12)`,
		d.ID, d.DeviceCodeHash, d.UserCodeHash, d.ClientID, d.Resource, d.FamilyID, d.Status, d.KeyID, d.UserID,
		d.IntervalSeconds, d.ExpiresAt.UTC(), d.CreatedAt.UTC())
	return err
}

// OAuthDeviceCodeByUserCode returns the device code with that user-code hash.
func (r *CompanionOAuthRepository) OAuthDeviceCodeByUserCode(ctx context.Context, userCodeHash string) (*persistence.OAuthDeviceCode, error) {
	return r.oneDevice(ctx, `SELECT `+oauthDeviceCols+` FROM companion_oauth_device_codes WHERE user_code_hash = $1`, userCodeHash)
}

// DecideOAuthDeviceCode approves or denies a pending device code, once.
func (r *CompanionOAuthRepository) DecideOAuthDeviceCode(ctx context.Context, id string, approve bool, keyID, userID string, now time.Time) (bool, error) {
	status := persistence.OAuthDeviceDenied
	if approve {
		status = persistence.OAuthDeviceApproved
	}
	res, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_device_codes SET status = $1, key_id = NULLIF($2, ''), user_id = $3, decided_at = $4
		WHERE id = $5 AND status = $6`, status, keyID, userID, now.UTC(), id, persistence.OAuthDevicePending)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// PollOAuthDeviceCode records a poll and returns the row as it was before it.
func (r *CompanionOAuthRepository) PollOAuthDeviceCode(ctx context.Context, deviceCodeHash string, now time.Time) (*persistence.OAuthDeviceCode, error) {
	d, err := r.oneDevice(ctx, `SELECT `+oauthDeviceCols+` FROM companion_oauth_device_codes WHERE device_code_hash = $1`, deviceCodeHash)
	if err != nil {
		return nil, err
	}
	_, err = r.db.ExecContext(ctx, `UPDATE companion_oauth_device_codes SET last_polled_at = $1 WHERE id = $2`, now.UTC(), d.ID)
	return d, err
}

// SlowDownOAuthDeviceCode raises a device code's polling interval.
func (r *CompanionOAuthRepository) SlowDownOAuthDeviceCode(ctx context.Context, id string, seconds int) error {
	_, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_device_codes SET interval_seconds = interval_seconds + $1 WHERE id = $2`, seconds, id)
	return err
}

// ConsumeOAuthDeviceCode claims an approved device code, once.
func (r *CompanionOAuthRepository) ConsumeOAuthDeviceCode(ctx context.Context, deviceCodeHash string, now time.Time) (*persistence.OAuthDeviceCode, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE companion_oauth_device_codes SET consumed_at = $1
		WHERE device_code_hash = $2 AND status = $3 AND consumed_at IS NULL`, now.UTC(), deviceCodeHash, persistence.OAuthDeviceApproved)
	if err != nil {
		return nil, err
	}
	won, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	d, err := r.oneDevice(ctx, `SELECT `+oauthDeviceCols+` FROM companion_oauth_device_codes WHERE device_code_hash = $1`, deviceCodeHash)
	if err != nil {
		return nil, err
	}
	switch {
	case won == 1:
		return d, nil
	case d.Status == persistence.OAuthDeviceApproved && d.ConsumedAt != nil:
		return d, persistence.ErrOAuthConsumed
	}
	return nil, persistence.ErrNotFound
}

func (r *CompanionOAuthRepository) oneDevice(ctx context.Context, q string, args ...any) (*persistence.OAuthDeviceCode, error) {
	var d persistence.OAuthDeviceCode
	var polled, decided, consumed sql.NullTime
	err := r.db.QueryRowContext(ctx, q, args...).Scan(&d.ID, &d.DeviceCodeHash, &d.UserCodeHash, &d.ClientID, &d.Resource, &d.FamilyID,
		&d.Status, &d.KeyID, &d.UserID, &d.IntervalSeconds, &polled, &d.ExpiresAt, &d.CreatedAt, &decided, &consumed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.LastPolledAt, d.DecidedAt, d.ConsumedAt = nullTime(polled), nullTime(decided), nullTime(consumed)
	return &d, nil
}
