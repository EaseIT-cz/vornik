package service

// Found 2026-12-03 at e2e-lane (an RPM install on a Fedora 45 VM, run on
// SQLite for the #909 check): the config-reload broadcast started a Postgres
// LISTEN on SQLite, because the shipped config keeps database.host and port,
// and retried it every few seconds forever ("LISTEN connection attempt
// failed"), and every reload's pg_notify failed. The broadcast is a Postgres
// feature (horizontal scaling design, correction 2026-12-03).

import (
	"testing"

	"vornik.io/vornik/internal/config"
)

func TestConfigReloadBroadcast_OnlyOnPostgres(t *testing.T) {
	pg := config.DatabaseConfig{Host: "localhost", Port: 5432, User: "vornik", Name: "vornik", Password: "x"}
	if !configReloadBroadcastApplies(pg) {
		t.Error("the default (postgres) driver must broadcast")
	}
	pg.Driver = "postgres"
	if !configReloadBroadcastApplies(pg) {
		t.Error("the postgres driver must broadcast")
	}
	sq := pg
	sq.Driver = "sqlite"
	if configReloadBroadcastApplies(sq) {
		t.Error("sqlite with leftover postgres host fields must not start a LISTEN or NOTIFY")
	}
}
