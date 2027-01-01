package persistence

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Schedules a broker key proposed and a person approved (GitHub #1155;
// agent-administered Vornik design §17.8).

// States of a BrokerKeySchedule.
const (
	BrokerKeySchedulePending = "pending"
	BrokerKeyScheduleActive  = "active"
	BrokerKeyScheduleStopped = "stopped"
)

// BrokerKeySchedule is one proposed or approved schedule. It never changes: a
// change is a new row that replaces this one.
type BrokerKeySchedule struct {
	ID         string
	ProjectID  string
	APIKeyID   string // follows a rotation
	WorkflowID string
	RequestID  string // the approval request
	// Doc is the canonical document the person is shown and approves, and
	// DocSHA256 its approval.CanonicalSHA256. What runs is read from Doc.
	Doc              []byte
	DocSHA256        string
	State            string
	CreatedAt        time.Time
	ApprovedAt       *time.Time
	ApprovedByDevice string
	StoppedAt        *time.Time
	StoppedBy        string // "key:<id>", "device:<id>" or "replaced:<schedule id>"
}

var (
	// ErrBrokerKeyScheduleLimit means the key already has its maximum of active
	// schedules. Nothing was written.
	ErrBrokerKeyScheduleLimit = errors.New("persistence: the key already has its maximum of active schedules")
	// ErrBrokerKeyScheduleNoTransition means the row is not pending, or holds
	// another document than the approved one. Nothing was written.
	ErrBrokerKeyScheduleNoTransition = errors.New("persistence: the schedule is not waiting for this approval")
)

// BrokerKeyScheduleKept is how long a stopped or never approved schedule is
// kept; Create deletes the key's older ones.
const BrokerKeyScheduleKept = 90 * 24 * time.Hour

// BrokerKeyScheduleRepository persists them.
type BrokerKeyScheduleRepository interface {
	// Create inserts a pending schedule.
	Create(ctx context.Context, s BrokerKeySchedule) error
	// Get returns ErrNotFound for an unknown id.
	Get(ctx context.Context, id string) (*BrokerKeySchedule, error)
	// ListByKey returns a key's active schedules, then at most limit others,
	// each newest first.
	ListByKey(ctx context.Context, keyID string, limit int) ([]BrokerKeySchedule, error)
	// ListActive returns every active schedule, oldest first.
	ListActive(ctx context.Context) ([]BrokerKeySchedule, error)
	// Activate makes a pending schedule active if its document hash is
	// docSHA256, and stops the schedule it replaces if that one is active and
	// the same key's, in one transaction. A repeat for the same document is
	// nil. ErrBrokerKeyScheduleLimit when the key would have more than
	// maxActive; ErrBrokerKeyScheduleNoTransition otherwise.
	Activate(ctx context.Context, id, docSHA256, deviceID, replaces string, maxActive int, now time.Time) error
	// Stop ends a pending or active schedule; false when it was neither.
	Stop(ctx context.Context, id, by string, now time.Time) (bool, error)
}

// SQLBrokerKeyScheduleRepository is the one implementation for both drivers:
// $n placeholders and standard SQL.
type SQLBrokerKeyScheduleRepository struct {
	db DBTX
	at func(time.Time) any
	// lockKey serialises activations of one key, so two cannot both count
	// themselves under the maximum. nil on SQLite, where the transaction's
	// first UPDATE takes the only writer lock.
	lockKey func(ctx context.Context, q DBTX, scheduleID string) error
}

var _ BrokerKeyScheduleRepository = (*SQLBrokerKeyScheduleRepository)(nil)

// NewSQLBrokerKeyScheduleRepository builds the repository; at turns a time
// into the driver's argument.
func NewSQLBrokerKeyScheduleRepository(db DBTX, at func(time.Time) any, lockKey func(context.Context, DBTX, string) error) *SQLBrokerKeyScheduleRepository {
	return &SQLBrokerKeyScheduleRepository{db: db, at: at, lockKey: lockKey}
}

const brokerKeyScheduleColumns = `id, project_id, api_key_id, workflow_id, request_id, doc, doc_sha256, state,
	created_at, approved_at, approved_by_device, stopped_at, stopped_by`

func scanBrokerKeySchedule(row interface{ Scan(...any) error }) (*BrokerKeySchedule, error) {
	var s BrokerKeySchedule
	var doc string
	var created, approved, stopped missionTime
	err := row.Scan(&s.ID, &s.ProjectID, &s.APIKeyID, &s.WorkflowID, &s.RequestID, &doc, &s.DocSHA256, &s.State,
		&created, &approved, &s.ApprovedByDevice, &stopped, &s.StoppedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	s.Doc, s.CreatedAt, s.ApprovedAt, s.StoppedAt = []byte(doc), created.value(), approved.t, stopped.t
	return &s, nil
}

// Create implements BrokerKeyScheduleRepository.
func (r *SQLBrokerKeyScheduleRepository) Create(ctx context.Context, s BrokerKeySchedule) error {
	return RunInTx(ctx, r.db, func(q DBTX) error {
		if _, err := q.ExecContext(ctx, `DELETE FROM broker_key_schedules
			WHERE api_key_id = $1 AND state <> 'active' AND created_at < $2`,
			s.APIKeyID, r.at(s.CreatedAt.Add(-BrokerKeyScheduleKept))); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, `INSERT INTO broker_key_schedules
			(id, project_id, api_key_id, workflow_id, request_id, doc, doc_sha256, state, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', $8)`,
			s.ID, s.ProjectID, s.APIKeyID, s.WorkflowID, s.RequestID, string(s.Doc), s.DocSHA256, r.at(s.CreatedAt))
		return err
	})
}

// Get implements BrokerKeyScheduleRepository.
func (r *SQLBrokerKeyScheduleRepository) Get(ctx context.Context, id string) (*BrokerKeySchedule, error) {
	return getBrokerKeySchedule(ctx, r.db, id)
}

func getBrokerKeySchedule(ctx context.Context, q DBTX, id string) (*BrokerKeySchedule, error) {
	return scanBrokerKeySchedule(q.QueryRowContext(ctx, `SELECT `+brokerKeyScheduleColumns+` FROM broker_key_schedules WHERE id = $1`, id))
}

// ListByKey implements BrokerKeyScheduleRepository.
func (r *SQLBrokerKeyScheduleRepository) ListByKey(ctx context.Context, keyID string, limit int) ([]BrokerKeySchedule, error) {
	active, err := r.list(ctx, `WHERE api_key_id = $1 AND state = 'active' ORDER BY created_at DESC, id`, keyID)
	if err != nil {
		return nil, err
	}
	rest, err := r.list(ctx, `WHERE api_key_id = $1 AND state <> 'active' ORDER BY created_at DESC, id LIMIT $2`, keyID, limit)
	return append(active, rest...), err
}

// ListActive implements BrokerKeyScheduleRepository.
func (r *SQLBrokerKeyScheduleRepository) ListActive(ctx context.Context) ([]BrokerKeySchedule, error) {
	return r.list(ctx, `WHERE state = 'active' ORDER BY created_at, id`)
}

func (r *SQLBrokerKeyScheduleRepository) list(ctx context.Context, rest string, args ...any) ([]BrokerKeySchedule, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+brokerKeyScheduleColumns+` FROM broker_key_schedules `+rest, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []BrokerKeySchedule
	for rows.Next() {
		s, err := scanBrokerKeySchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

// Activate implements BrokerKeyScheduleRepository.
func (r *SQLBrokerKeyScheduleRepository) Activate(ctx context.Context, id, docSHA256, deviceID, replaces string, maxActive int, now time.Time) error {
	return RunInTx(ctx, r.db, func(q DBTX) error {
		if r.lockKey != nil {
			if err := r.lockKey(ctx, q, id); err != nil {
				return err
			}
		}
		res, err := q.ExecContext(ctx, `UPDATE broker_key_schedules
			SET state = 'active', approved_at = $1, approved_by_device = $2
			WHERE id = $3 AND doc_sha256 = $4 AND state = 'pending'`, r.at(now), deviceID, id, docSHA256)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		s, err := getBrokerKeySchedule(ctx, q, id)
		if errors.Is(err, ErrNotFound) {
			return ErrBrokerKeyScheduleNoTransition
		}
		if err != nil {
			return err
		}
		if n == 0 {
			if s.State == BrokerKeyScheduleActive && s.DocSHA256 == docSHA256 {
				return nil // applied before a crash
			}
			return ErrBrokerKeyScheduleNoTransition
		}
		if replaces != "" {
			if _, err := q.ExecContext(ctx, `UPDATE broker_key_schedules SET state = 'stopped', stopped_at = $1, stopped_by = $2
				WHERE id = $3 AND api_key_id = $4 AND state = 'active'`, r.at(now), "replaced:"+id, replaces, s.APIKeyID); err != nil {
				return err
			}
		}
		var active int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM broker_key_schedules
			WHERE api_key_id = $1 AND state = 'active'`, s.APIKeyID).Scan(&active); err != nil {
			return err
		}
		if active > maxActive {
			return ErrBrokerKeyScheduleLimit
		}
		return nil
	})
}

// Stop implements BrokerKeyScheduleRepository.
func (r *SQLBrokerKeyScheduleRepository) Stop(ctx context.Context, id, by string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE broker_key_schedules SET state = 'stopped', stopped_at = $1, stopped_by = $2
		WHERE id = $3 AND state IN ('pending', 'active')`, r.at(now), by, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
