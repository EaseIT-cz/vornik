package api

import (
	"context"
	"fmt"

	"vornik.io/vornik/internal/persistence/postgres"
)

// poolFigures is what db_pool_headroom decides from: this daemon's pool and
// the server's connection slots (storage design, "The Postgres pool size is a
// setting, checked against the server", GitHub #1042).
type poolFigures struct {
	limit int // this pool's max open connections (database/sql: 0 = unlimited)
	own   int // connections this pool holds now
	slots postgres.ConnectionSlots
}

// poolHeadroomVerdict turns the figures into a status and message. Others are
// the slots held outside this pool, clamped at zero (a connection opened but
// not yet visible could make it negative; the clamp leans towards OK, which is
// safe only because a role that cannot see every session is SKIPPED first).
func poolHeadroomVerdict(f poolFigures) (status, message string) {
	s := f.slots
	usable := s.MaxConnections - s.SuperuserReserved - s.Reserved
	figures := fmt.Sprintf("max_connections %d, reserved %d (superuser %d, other %d)",
		s.MaxConnections, s.SuperuserReserved+s.Reserved, s.SuperuserReserved, s.Reserved)
	if f.limit <= 0 {
		return "WARNING", fmt.Sprintf("this daemon's pool is unlimited; set database.max_open_conns (%s)", figures)
	}
	if f.limit > usable {
		return "WARNING", fmt.Sprintf("this daemon alone may open %d connections, more than the %d the server allows ordinary roles (%s); lower database.max_open_conns",
			f.limit, usable, figures)
	}
	if !s.SeesAll {
		return "SKIPPED", fmt.Sprintf("sharing not examined: this role sees only its own sessions; grant it pg_read_all_stats (or run the doctor with a role that has it) to count other clients. This pool's limit %d fits the server alone (%s)",
			f.limit, figures)
	}
	others := s.Held - f.own
	if others < 0 {
		others = 0
	}
	room := usable - others
	held := fmt.Sprintf("other clients hold %d now (a snapshot: an idle daemon holds few)", others)
	if f.limit > room {
		return "WARNING", fmt.Sprintf("this daemon may open %d connections but %d are free for it: %s, %s. Lower database.max_open_conns, here or on the other daemons sharing this server",
			f.limit, room, figures, held)
	}
	more := (room - f.limit) / f.limit
	return "OK", fmt.Sprintf("this daemon may open %d connections and %d are free for it (%d more pools this size fit): %s, %s",
		f.limit, room, more, figures, held)
}

// checkDBPoolHeadroom is db_pool_headroom: does this daemon's pool fit the
// PostgreSQL server's max_connections beside the server's other clients?
func (h *DoctorHandlers) checkDBPoolHeadroom(ctx context.Context) DoctorCheck {
	const name = "db_pool_headroom"
	switch {
	case !h.dbCreds.known:
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "daemon config not captured; pool not examined"}
	case h.dbCreds.driver == "sqlite":
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "driver sqlite: no connection limit to share"}
	case h.db == nil:
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no database handle; pool not examined"}
	}
	slots, err := postgres.ReadConnectionSlots(ctx, h.db)
	if err != nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "server limits not read: " + err.Error()}
	}
	st := h.db.Stats()
	status, msg := poolHeadroomVerdict(poolFigures{limit: st.MaxOpenConnections, own: st.OpenConnections, slots: slots})
	return DoctorCheck{Name: name, Status: status, Message: msg}
}
