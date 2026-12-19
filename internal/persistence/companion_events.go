package persistence

import (
	"context"
	"errors"
	"time"
)

// Companion event subscriptions (GitHub #1115): the event table and the
// per-key subscription. Design of record:
// https://docs.vornik.io,
// "Amendment, 2026-12-16", sections B (the event table) and D (subscriptions).
// The closed kind and state vocabularies live in internal/companionevents,
// which wraps Record with a vocabulary check.

// CompanionEventsLockKey is the bigint Record passes to pg_advisory_xact_lock
// before it draws an event id, so event ids commit in id order on Postgres
// (design section B, "Read order"). 0x76636D7065766E74 is "vcmpevnt" in ASCII.
// Frozen: two processes with different keys would not serialise.
const CompanionEventsLockKey int64 = 0x76636D7065766E74

// CompanionEvent is one row of companion_events. Bodies carry ids and closed
// states only: no argument, prompt, output, URL or secret is ever stored.
type CompanionEvent struct {
	ID        int64
	Kind      string
	SubjectID string
	State     string
	// ProjectID and Namespace are "" when the source has none (stored NULL).
	ProjectID string
	Namespace string
	CreatedAt time.Time
	// DedupeKey is set only where one event per key is allowed (the
	// budget_near_cap inbox event); "" is stored NULL and never conflicts.
	DedupeKey string
}

// CompanionEventRepository writes and reads companion_events.
type CompanionEventRepository interface {
	// Record inserts ev and returns its id. q is the caller's transaction
	// (a *sql.Tx), so the event commits with the change it describes; or the
	// pool, in which case Record runs in its own short transaction. On
	// Postgres it first takes pg_advisory_xact_lock(CompanionEventsLockKey),
	// held to the end of the transaction, so call it as the LAST statement of
	// a caller's transaction: every other event writer waits until that
	// transaction ends. A nil q uses the repository's own handle.
	//
	// With DedupeKey set, a second event with the same key inserts nothing and
	// Record returns id 0 and inserted false.
	Record(ctx context.Context, q DBTX, ev CompanionEvent) (id int64, inserted bool, err error)
	// ReadAfter returns up to limit events with id > cursor, in id order.
	ReadAfter(ctx context.Context, cursor int64, limit int) ([]CompanionEvent, error)
	// NewestID is the highest event id stored, 0 for none. A new subscription
	// starts its cursor here, so it receives no backlog.
	NewestID(ctx context.Context) (int64, error)
	// RetentionFloor is the highest event id retention has deleted, 0 when it
	// has deleted none. A cursor below it has lost events (design section B).
	RetentionFloor(ctx context.Context) (int64, error)
}

// Companion subscription states (design section D).
const (
	CompanionSubscriptionPendingApproval = "pending_approval"
	CompanionSubscriptionActive          = "active"
	CompanionSubscriptionDisabled        = "disabled"
)

// CompanionSubscription is one key's webhook subscription. One row per key.
type CompanionSubscription struct {
	ID       int64
	APIKeyID string
	URL      string
	// TokenFrom names a namespace credential holding the bearer, resolved at
	// each send; "" for no bearer. There is no plain-token field: the column
	// token is never read or written (GitHub #1150 C1-F7).
	TokenFrom string
	// Kinds is the subscribed set of event kinds.
	Kinds []string
	// Cursor is the id of the last event delivered.
	Cursor int64
	State  string
	// ApprovalRequestID is the request that approves URL while the row is
	// pending_approval.
	ApprovalRequestID string
	// PendingURL is a new URL awaiting PendingApprovalRequestID; URL keeps
	// receiving until it is approved.
	PendingURL               string
	PendingApprovalRequestID string
	CreatedAt                time.Time
	LastDeliveredAt          *time.Time
	FailingSince             *time.Time
}

// CompanionSubscriptionRepository stores companion_subscriptions. The state
// machine (design section D's table) is the caller's; these are its
// row-level steps. Every conditional step is a compare-and-set and reports
// whether it changed the row.
// ErrMalformedSubscription marks a subscription row whose stored kinds do
// not parse. ListByState skips such rows and returns the others with an
// error wrapping this, naming the skipped ids (GitHub #1150 C3-D9): one bad
// row must not stop every subscription's pass.
var ErrMalformedSubscription = errors.New("companion subscription row is malformed")

type CompanionSubscriptionRepository interface {
	// GetByKey returns the key's subscription, or ErrNotFound.
	GetByKey(ctx context.Context, apiKeyID string) (*CompanionSubscription, error)
	// GetByRequest returns the row waiting on requestID, as its first
	// request or a held URL's; ErrNotFound when none. A rotation moves a row
	// to the fresh key while its request still names the old one (GitHub
	// #1150 C1-F4).
	GetByRequest(ctx context.Context, requestID string) (*CompanionSubscription, error)
	// Upsert creates the key's row or replaces every field but id and
	// created_at. CreatedAt zero means now.
	Upsert(ctx context.Context, s CompanionSubscription) error
	// DeleteByKey deletes the key's row; true when there was one.
	DeleteByKey(ctx context.Context, apiKeyID string) (bool, error)
	// DeletePending deletes the key's row only while it is pending_approval
	// on requestID: a rejected or expired first request (stage 3).
	DeletePending(ctx context.Context, apiKeyID, requestID string) (bool, error)
	// ListByState returns every row in state, in id order.
	ListByState(ctx context.Context, state string) ([]CompanionSubscription, error)
	// AdvanceCursor sets cursor = to, last_delivered_at = at and clears
	// failing_since, if cursor still equals from.
	AdvanceCursor(ctx context.Context, apiKeyID string, from, to int64, at time.Time) (bool, error)
	// MarkFailing sets failing_since = at unless it is already set.
	MarkFailing(ctx context.Context, apiKeyID string, at time.Time) error
	// SetState moves the row from one state to another. Moving to active
	// also clears failing_since, so a re-enabled subscription starts a fresh
	// 7-day failure window (stage 3).
	SetState(ctx context.Context, apiKeyID, from, to string) (bool, error)
	// UpdateKinds replaces the subscribed kinds and nothing else (stage 3:
	// subscribe with the approved target changes kinds without a request).
	UpdateKinds(ctx context.Context, apiKeyID string, kinds []string) (bool, error)
	// HoldPendingURL sets pending_url and its request on an active or
	// disabled row; url keeps receiving until the request is approved.
	HoldPendingURL(ctx context.Context, apiKeyID, url, requestID string) (bool, error)
	// Activate moves a pending_approval row approved by requestID to active,
	// with its cursor at cursor.
	Activate(ctx context.Context, apiKeyID, requestID string, cursor int64) (bool, error)
	// PromotePendingURL makes pending_url the url, and tokenFrom the token
	// reference ("" for none), when requestID approved them, and clears the
	// pending fields. The row becomes active (from active or disabled) with
	// failing_since cleared; the cursor is kept.
	PromotePendingURL(ctx context.Context, apiKeyID, requestID, tokenFrom string) (bool, error)
	// ClearPendingURL drops a pending_url whose request (requestID) was
	// rejected or expired; the old url stays.
	ClearPendingURL(ctx context.Context, apiKeyID, requestID string) (bool, error)
}

// APIKeyRotationCreator is the optional APIKeyRepository step a key
// rotation uses (GitHub #1115 stage 3; operator decision 2026-12-16: a
// rotated key keeps its event subscription). CreateRotated inserts fresh
// and moves priorID's subscription to it in one transaction, before the
// caller revokes priorID (which would otherwise delete the subscription).
// For an agent admin key it also revokes priorID first, in the same
// transaction: migration 210 allows one live agent admin key per
// namespace, so the plain Create of its replacement could never succeed.
type APIKeyRotationCreator interface {
	CreateRotated(ctx context.Context, fresh *APIKey, priorID string) error
}

// CreateRotatedKey creates a rotation's replacement key through
// CreateRotated when repo has it, else through Create (test doubles).
func CreateRotatedKey(ctx context.Context, repo APIKeyRepository, fresh *APIKey, priorID string) error {
	if rc, ok := repo.(APIKeyRotationCreator); ok {
		return rc.CreateRotated(ctx, fresh, priorID)
	}
	return repo.Create(ctx, fresh)
}
