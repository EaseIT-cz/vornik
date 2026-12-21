package api

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// GitHub #1194 (found at production, 2026-12-20: a database recreated on a
// newer glibc needed a collation rebuild by hand, #1101, and nothing
// reported the mismatch). Lower because: the observation was the server's
// own log line; this check is the doctor's report of the same catalog fact,
// driven through sqlmock.
func TestDoctorPostgresCollation_1194(t *testing.T) {
	cols := []string{"datname", "datcollversion", "actual"}
	cases := []struct {
		name   string
		rows   *sqlmock.Rows
		status string
		says   []string
	}{
		{"all match", sqlmock.NewRows(cols).AddRow("postgres", "2.41", "2.41").AddRow("vornik", "2.41", "2.41"),
			"OK", []string{"2 database(s) examined"}},
		{"one mismatched", sqlmock.NewRows(cols).AddRow("postgres", "2.41", "2.41").AddRow("vornik", "2.36", "2.41"),
			"WARNING", []string{"1 of 2 database(s)", "vornik: recorded 2.36, the server provides 2.41", "vornik-update.sh", "REFRESH COLLATION VERSION"}},
		{"no version recorded (C locale) is not a mismatch", sqlmock.NewRows(cols).AddRow("vornik", "", ""),
			"OK", []string{"1 database(s) examined"}},
	}
	for _, tc := range cases {
		h, mock := doctorCovHandlers(t)
		mock.ExpectQuery("FROM pg_database").WillReturnRows(tc.rows)
		c := h.checkPostgresCollation(context.Background())
		if c.Status != tc.status {
			t.Errorf("%s: status %s, want %s (%s)", tc.name, c.Status, tc.status, c.Message)
		}
		for _, s := range tc.says {
			if !strings.Contains(c.Message, s) {
				t.Errorf("%s: message %q lacks %q", tc.name, c.Message, s)
			}
		}
	}
}

func TestDoctorPostgresCollation_SQLiteAndErrorsSkip_1194(t *testing.T) {
	h, _ := doctorCovHandlers(t)
	h.dbCreds = dbCredentialSnapshot{known: true, driver: "sqlite"}
	if c := h.checkPostgresCollation(context.Background()); c.Status != "SKIPPED" {
		t.Errorf("sqlite: status %s, want SKIPPED", c.Status)
	}
	h, mock := doctorCovHandlers(t)
	mock.ExpectQuery("FROM pg_database").WillReturnError(errors.New("boom"))
	if c := h.checkPostgresCollation(context.Background()); c.Status != "SKIPPED" || !strings.Contains(c.Message, "not examined") {
		t.Errorf("query error: got %s %q, want SKIPPED, not examined", c.Status, c.Message)
	}
}
