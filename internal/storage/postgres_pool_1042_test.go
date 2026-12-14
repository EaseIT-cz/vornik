package storage

import (
	"testing"

	"vornik.io/vornik/internal/config"
)

// GitHub #1042: openPostgres used literal pool limits (25 open, 5 idle); it
// now takes the configured ones, defaults applied by PoolLimits.
func TestPostgresConfigFor_PoolFromConfig_1042(t *testing.T) {
	got := postgresConfigFor(config.DatabaseConfig{MaxOpenConns: 8, MaxIdleConns: 2})
	if got.MaxOpenConns != 8 || got.MaxIdleConns != 2 {
		t.Fatalf("configured pool: %d/%d, want 8/2", got.MaxOpenConns, got.MaxIdleConns)
	}
	got = postgresConfigFor(config.DatabaseConfig{})
	if got.MaxOpenConns != config.DefaultDBMaxOpenConns || got.MaxIdleConns != config.DefaultDBMaxIdleConns {
		t.Fatalf("default pool: %d/%d", got.MaxOpenConns, got.MaxIdleConns)
	}
}
