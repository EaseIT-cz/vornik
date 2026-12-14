package api

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence/postgres"
)

// GitHub #1042 (found 2026-12-06: five daemons at 25 connections each
// exhausted a server's max_connections 100). Each branch of the verdict, with
// the numbers in the message and the setting named where it must change.
func TestPoolHeadroomVerdict_1042(t *testing.T) {
	server := func(held int, seesAll bool) postgres.ConnectionSlots {
		return postgres.ConnectionSlots{MaxConnections: 100, SuperuserReserved: 3, Held: held, SeesAll: seesAll}
	}
	for _, tc := range []struct {
		name   string
		f      poolFigures
		status string
		want   []string
	}{
		{"the incident: four other daemons hold 80", poolFigures{limit: 25, own: 5, slots: server(85, true)}, "WARNING",
			[]string{"database.max_open_conns", "17 are free", "other clients hold 80"}},
		{"fits alone on a quiet server", poolFigures{limit: 25, own: 2, slots: server(4, true)}, "OK",
			[]string{"95 are free", "2 more pools"}},
		{"cannot see other roles", poolFigures{limit: 25, own: 2, slots: server(2, false)}, "SKIPPED",
			[]string{"pg_read_all_stats", "fits the server alone"}},
		{"alone above the limit, visibility irrelevant", poolFigures{limit: 120, own: 1, slots: server(1, false)}, "WARNING",
			[]string{"alone may open 120", "97"}},
		{"unlimited pool", poolFigures{limit: 0, own: 1, slots: server(1, true)}, "WARNING",
			[]string{"unlimited", "database.max_open_conns"}},
		{"PostgreSQL 16 reserved_connections counted", poolFigures{limit: 25, own: 0,
			slots: postgres.ConnectionSlots{MaxConnections: 30, SuperuserReserved: 3, Reserved: 5, SeesAll: true}}, "WARNING",
			[]string{"22", "other 5"}},
		{"others clamped at zero", poolFigures{limit: 25, own: 9, slots: server(4, true)}, "OK",
			[]string{"97 are free", "other clients hold 0"}},
	} {
		status, msg := poolHeadroomVerdict(tc.f)
		if status != tc.status {
			t.Errorf("%s: status %s, want %s (%s)", tc.name, status, tc.status, msg)
		}
		for _, w := range tc.want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: message %q lacks %q", tc.name, msg, w)
			}
		}
	}
}

func TestCheckDBPoolHeadroom_SkipsWithoutPostgres_1042(t *testing.T) {
	h := &DoctorHandlers{}
	if c := h.checkDBPoolHeadroom(t.Context()); c.Status != "SKIPPED" {
		t.Fatalf("config not captured: %+v", c)
	}
	h.dbCreds = dbCredentialSnapshot{known: true, driver: "sqlite"}
	if c := h.checkDBPoolHeadroom(t.Context()); c.Status != "SKIPPED" || !strings.Contains(c.Message, "sqlite") {
		t.Fatalf("sqlite: %+v", c)
	}
}
