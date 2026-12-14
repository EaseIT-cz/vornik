package postgres

import (
	"context"
	"database/sql"
	"fmt"
)

// ConnectionSlots is what the server says about its connection limit, for
// the doctor's db_pool_headroom check (storage design, "The Postgres pool
// size is a setting, checked against the server", GitHub #1042).
type ConnectionSlots struct {
	MaxConnections    int  // max_connections
	SuperuserReserved int  // superuser_reserved_connections
	Reserved          int  // reserved_connections (PostgreSQL 16+), else 0
	Held              int  // backends holding a slot: client backends and walsenders
	SeesAll           bool // superuser or pg_read_all_stats member: Held counts every role's sessions
}

// connectionSlotsQuery reads the limits and the slots in use in one round
// trip. Without SeesAll, pg_stat_activity shows only this role's own
// sessions, so Held is a lower bound and the caller must not compute room
// from it. reserved_connections is read missing-ok: absent before 16.
const connectionSlotsQuery = `
SELECT current_setting('max_connections')::int,
       current_setting('superuser_reserved_connections')::int,
       COALESCE(NULLIF(current_setting('reserved_connections', true), '')::int, 0),
       (SELECT count(*) FROM pg_stat_activity WHERE backend_type IN ('client backend', 'walsender'))::int,
       COALESCE((SELECT rolsuper FROM pg_roles WHERE rolname = current_user), false)
         OR pg_has_role(current_user, 'pg_read_all_stats', 'member')`

// ReadConnectionSlots runs connectionSlotsQuery on db.
func ReadConnectionSlots(ctx context.Context, db *sql.DB) (ConnectionSlots, error) {
	var s ConnectionSlots
	err := db.QueryRowContext(ctx, connectionSlotsQuery).
		Scan(&s.MaxConnections, &s.SuperuserReserved, &s.Reserved, &s.Held, &s.SeesAll)
	if err != nil {
		return ConnectionSlots{}, fmt.Errorf("read connection slots: %w", err)
	}
	return s, nil
}
