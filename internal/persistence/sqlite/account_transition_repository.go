package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
	"vornik.io/vornik/internal/persistence"
)

// AccountTransitionRepository implements durable account generations on sqlite.
type AccountTransitionRepository struct{ db persistence.DBTX }

// NewAccountTransitionRepository wires the transaction-capable repository.
func NewAccountTransitionRepository(db persistence.DBTX) *AccountTransitionRepository {
	return &AccountTransitionRepository{db: db}
}

var _ persistence.AccountTransitionRepository = (*AccountTransitionRepository)(nil)

func (r *AccountTransitionRepository) transaction(ctx context.Context, fn func(persistence.DBTX) error) error {
	tx, owns, err := persistence.BeginTx(ctx, r.db, nil)
	if err != nil {
		return err
	}
	if !owns {
		return fn(r.db)
	}
	defer func() { _ = tx.Rollback() }()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type accountState struct {
	epoch int64
	busy  bool
	owner string
}

// Every multi-row operation sorts by the SAME total lexical scope-key order.
// daemon precedes ns: solely because those key prefixes sort that way.
func lockAccountStates(ctx context.Context, x persistence.DBTX, scopes []string) (map[string]accountState, error) {
	scopes = append([]string(nil), scopes...)
	sort.Strings(scopes)
	out := make(map[string]accountState, len(scopes))
	for _, scope := range scopes {
		if _, ok := out[scope]; ok {
			continue
		}
		if _, err := x.ExecContext(ctx, `INSERT INTO agent_account_transitions(scope) VALUES (?) ON CONFLICT(scope) DO NOTHING`, scope); err != nil {
			return nil, err
		}
		var s accountState
		if err := x.QueryRowContext(ctx, `SELECT epoch,busy,owner FROM agent_account_transitions WHERE scope = ?`, scope).Scan(&s.epoch, &s.busy, &s.owner); err != nil {
			return nil, err
		}
		out[scope] = s
	}
	return out, nil
}
func checkAccountGuard(ctx context.Context, x persistence.DBTX, ns string, guard persistence.AccountDecisionGuard) error {
	if ns == "" {
		return nil
	}
	if len(guard) != 2 {
		return persistence.ErrAccountTransition
	}
	expected := map[string]int64{}
	for _, e := range guard {
		expected[e.Scope] = e.Epoch
	}
	if len(expected) != 2 {
		return persistence.ErrAccountTransition
	}
	scopes := []string{persistence.AccountDaemonScope, persistence.AccountNamespaceScope(ns)}
	states, err := lockAccountStates(ctx, x, scopes)
	if err != nil {
		return err
	}
	for _, scope := range scopes {
		epoch, ok := expected[scope]
		s := states[scope]
		if !ok || s.busy || s.epoch != epoch {
			return persistence.ErrAccountTransition
		}
	}
	return nil
}

// ReadDecisionEpoch reads both steady generations under canonical scope locks.
func (r *AccountTransitionRepository) ReadDecisionEpoch(ctx context.Context, ns string) (out persistence.AccountDecisionGuard, err error) {
	err = r.transaction(ctx, func(x persistence.DBTX) error {
		scopes := []string{persistence.AccountDaemonScope, persistence.AccountNamespaceScope(ns)}
		states, e := lockAccountStates(ctx, x, scopes)
		if e != nil {
			return e
		}
		for _, scope := range scopes {
			s := states[scope]
			if s.busy {
				return persistence.ErrAccountTransition
			}
			out = append(out, persistence.AccountEpoch{Scope: scope, Epoch: s.epoch})
		}
		return nil
	})
	return
}

// Begin advances the scope generation and records its busy owner.
func (r *AccountTransitionRepository) Begin(ctx context.Context, scope, owner, operation string, now time.Time) (ticket persistence.AccountTransitionTicket, err error) {
	if scope == "" || owner == "" {
		return ticket, persistence.ErrAccountTransition
	}
	err = r.transaction(ctx, func(x persistence.DBTX) error {
		var e error
		ticket, e = beginAccountState(ctx, x, scope, owner, operation, now)
		return e
	})
	return
}
func beginAccountState(ctx context.Context, x persistence.DBTX, scope, owner, operation string, now time.Time) (ticket persistence.AccountTransitionTicket, err error) {
	states, e := lockAccountStates(ctx, x, []string{scope})
	if e != nil {
		return ticket, e
	}
	s := states[scope]
	if s.busy || s.epoch == math.MaxInt64 {
		return ticket, persistence.ErrAccountTransition
	}
	_, e = x.ExecContext(ctx, `UPDATE agent_account_transitions SET epoch=?,busy=TRUE,owner=?,operation=?,started_at=? WHERE scope=?`, s.epoch+1, owner, operation, sqliteTime(now), scope)
	if e == nil {
		ticket = persistence.AccountTransitionTicket{Scope: scope, Epoch: s.epoch + 1, Owner: owner}
	}
	return ticket, e
}

// Finish atomically publishes prepared rows and clears the validated busy owner.
func (r *AccountTransitionRepository) Finish(ctx context.Context, t persistence.AccountTransitionTicket, p persistence.AccountPublication) error {
	return flushed(ctx, r.db, r.transaction(ctx, func(x persistence.DBTX) error {
		scopes := []string{t.Scope}
		if p.ExpectedDaemon != nil {
			if p.ExpectedDaemon.Scope != persistence.AccountDaemonScope {
				return persistence.ErrAccountTransition
			}
			scopes = append(scopes, persistence.AccountDaemonScope)
		}
		states, err := lockAccountStates(ctx, x, scopes)
		if err != nil {
			return err
		}
		s := states[t.Scope]
		if !s.busy || s.epoch != t.Epoch || s.owner != t.Owner {
			return persistence.ErrAccountTransition
		}
		if p.ExpectedDaemon != nil {
			d := states[persistence.AccountDaemonScope]
			if d.busy || d.epoch != p.ExpectedDaemon.Epoch {
				return persistence.ErrAccountTransition
			}
		}
		if err = publishAccountRows(ctx, x, p); err != nil {
			return err
		}
		if _, err = x.ExecContext(ctx, `UPDATE agent_account_transitions SET busy=FALSE,owner='',operation='' WHERE scope=?`, t.Scope); err != nil {
			return err
		}
		// A stored credential value (enterCredential's publication) is a
		// credential set event, last in this transaction (GitHub #1115,
		// event-subscriptions design sections B and C.5).
		if p.Secret != nil && p.Secret.Kind == "secret" {
			return recordCredentialEvent(ctx, x, p.Secret.Namespace, p.Secret.Name, "set")
		}
		return nil
	}))
}

// Abort is valid only when the service has proved no publication/verified rollback.
// It never reinstates grants or rewinds the incremented epoch.
func (r *AccountTransitionRepository) Abort(ctx context.Context, t persistence.AccountTransitionTicket) error {
	return r.Finish(ctx, t, persistence.AccountPublication{})
}

// publishAccountRows contains only named transaction-bound SQL operations.
func publishAccountRows(ctx context.Context, x persistence.DBTX, p persistence.AccountPublication) error {
	var err error
	if p.Secret != nil {
		if err = NewAgentSecretRepository(x).Upsert(ctx, *p.Secret); err != nil {
			return err
		}
	}
	if p.Token != nil {
		if err = NewMCPOAuthTokenRepository(x).Upsert(ctx, p.Token); err != nil {
			return err
		}
	}
	if p.DeleteToken != nil {
		if err = NewMCPOAuthTokenRepository(x).Delete(ctx, p.DeleteToken.ProjectID, p.DeleteToken.ServerName, ""); err != nil {
			return err
		}
	}
	for _, k := range p.DeleteTokens {
		if err = NewMCPOAuthTokenRepository(x).Delete(ctx, k.ProjectID, k.ServerName, ""); err != nil {
			return err
		}
	}
	grants := NewAgentGrantRepository(x)
	if p.Identity != nil {
		if err = grants.SetIntegrationIdentity(ctx, p.Identity.ProjectID, p.Identity.Integration, p.Identity.Identity); err != nil {
			return err
		}
	}
	for _, row := range p.Integrations {
		if err = grants.UpsertIntegration(ctx, row); err != nil {
			return err
		}
	}
	for _, row := range p.Removed {
		if err = grants.MarkIntegrationRemoved(ctx, row.ProjectID, row.Integration, row.At); err != nil {
			return err
		}
	}
	return nil
}

// BeginConfig validates both pre-snapshot epochs before namespace publication.
func (r *AccountTransitionRepository) BeginConfig(ctx context.Context, scope, owner, operation string, now time.Time, guard persistence.AccountDecisionGuard) (ticket persistence.AccountTransitionTicket, err error) {
	if !strings.HasPrefix(scope, "ns:") || scope == "ns:" || owner == "" {
		return ticket, persistence.ErrAccountTransition
	}
	ns := strings.TrimPrefix(scope, "ns:")
	err = r.transaction(ctx, func(x persistence.DBTX) error {
		if e := checkAccountGuard(ctx, x, ns, guard); e != nil {
			return e
		}
		var e error
		ticket, e = beginAccountState(ctx, x, scope, owner, operation, now)
		return e
	})
	return
}

var _ persistence.AccountTransitionRecovery = (*AccountTransitionRepository)(nil)

// ListBusy implements persistence.AccountTransitionRecovery (design 22
// §22.2.16b, GitHub #669 item 3).
func (r *AccountTransitionRepository) ListBusy(ctx context.Context) ([]persistence.AccountTransitionRow, int, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT scope,epoch,busy,owner,operation,started_at FROM agent_account_transitions ORDER BY scope`)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var busy []persistence.AccountTransitionRow
	examined := 0
	for rows.Next() {
		var a persistence.AccountTransitionRow
		if err := rows.Scan(&a.Scope, &a.Epoch, &a.Busy, &a.Owner, &a.Operation, &a.StartedAt); err != nil {
			return nil, 0, err
		}
		examined++
		if a.Busy {
			busy = append(busy, a)
		}
	}
	return busy, examined, rows.Err()
}

// Recover implements persistence.AccountTransitionRecovery: the reviewed
// controlled-recovery CAS, exactly one row, in one write transaction (the
// SQLite driver's transactions take the write lock at BEGIN, so the read of
// the before-values and the CAS see one state).
func (r *AccountTransitionRepository) Recover(ctx context.Context, scope string, epoch int64, owner string) (persistence.AccountTransitionRow, error) {
	var before persistence.AccountTransitionRow
	err := r.transaction(ctx, func(x persistence.DBTX) error {
		err := x.QueryRowContext(ctx, `SELECT scope,epoch,busy,owner,operation,started_at FROM agent_account_transitions WHERE scope=?`, scope).
			Scan(&before.Scope, &before.Epoch, &before.Busy, &before.Owner, &before.Operation, &before.StartedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return persistence.ErrAccountTransition
		}
		if err != nil {
			return err
		}
		res, err := x.ExecContext(ctx, `UPDATE agent_account_transitions SET epoch=epoch+1,busy=0,owner='',operation='' WHERE scope=? AND epoch=? AND owner=? AND busy`, scope, epoch, owner)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return persistence.ErrAccountTransition
		}
		return nil
	})
	if err != nil {
		return persistence.AccountTransitionRow{}, err
	}
	return before, nil
}
