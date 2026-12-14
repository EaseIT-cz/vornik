package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1042 (found 2026-12-06: the pool was a literal 25 per daemon and
// five daemons exhausted a shared server). The two settings parse, zero means
// the default (not unlimited), and the loader refuses a negative value or an
// idle limit above the effective open limit, naming the key.
func TestDatabasePoolSettings_1042(t *testing.T) {
	var d DatabaseConfig
	if err := yaml.Unmarshal([]byte("max_open_conns: 10\nmax_idle_conns: 3\n"), &d); err != nil {
		t.Fatal(err)
	}
	if open, idle := d.PoolLimits(); open != 10 || idle != 3 {
		t.Fatalf("parsed limits: %d/%d, want 10/3", open, idle)
	}
	if open, idle := (DatabaseConfig{}).PoolLimits(); open != DefaultDBMaxOpenConns || idle != DefaultDBMaxIdleConns {
		t.Fatalf("zero: %d/%d, want the defaults %d/%d", open, idle, DefaultDBMaxOpenConns, DefaultDBMaxIdleConns)
	}
	for _, tc := range []struct {
		d    DatabaseConfig
		want string
	}{
		{DatabaseConfig{MaxOpenConns: -1}, "database.max_open_conns"},
		{DatabaseConfig{MaxIdleConns: -1}, "database.max_idle_conns"},
		{DatabaseConfig{MaxIdleConns: 30}, "must not exceed database.max_open_conns (25)"},
		{DatabaseConfig{MaxOpenConns: 4, MaxIdleConns: 5}, "(5) must not exceed database.max_open_conns (4)"},
	} {
		err := tc.d.validatePool()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: got %v, want a refusal containing %q", tc.d, err, tc.want)
		}
	}
	if err := (DatabaseConfig{MaxOpenConns: 4, MaxIdleConns: 4}).validatePool(); err != nil {
		t.Errorf("idle equal to open must pass: %v", err)
	}
	// A small pool needs no idle setting: the idle default follows it down
	// (code review 52d8 F1: max_open_conns 1 to 4 were refused).
	for open := 1; open <= 5; open++ {
		d := DatabaseConfig{MaxOpenConns: open}
		if err := d.validatePool(); err != nil {
			t.Errorf("max_open_conns %d alone: %v", open, err)
		}
		if _, idle := d.PoolLimits(); idle != open {
			t.Errorf("max_open_conns %d alone: idle %d, want %d", open, idle, open)
		}
	}
	c := &Config{Database: DatabaseConfig{Driver: "postgres", Host: "h", Port: 5432, Name: "n", User: "u", MaxOpenConns: -2}}
	if err := c.validateDatabase(); err == nil || !strings.Contains(err.Error(), "max_open_conns") {
		t.Errorf("validateDatabase does not apply the pool check: %v", err)
	}
}
