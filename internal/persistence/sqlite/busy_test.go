package sqlite_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/lib/pq"

	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// Only the driver's typed busy error counts (GitHub #1128): not its text, not
// another SQLite error, not a Postgres one.
func TestIsBusy1128(t *testing.T) {
	busy := sqlitetest.BusyError(t)
	_, syntax := sqlitetest.File(t, "syntax.db").Exec("NOT SQL")
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"busy":             {busy, true},
		"busy, wrapped":    {fmt.Errorf("save: %w", busy), true},
		"the text alone":   {errors.New(busy.Error()), false},
		"a syntax error":   {syntax, false},
		"a Postgres error": {&pq.Error{Code: "55P03"}, false},
		"no error":         {nil, false},
	} {
		if got := sqlite.IsBusy(tc.err); got != tc.want {
			t.Errorf("%s: IsBusy(%v) = %v, want %v", name, tc.err, got, tc.want)
		}
	}
}
