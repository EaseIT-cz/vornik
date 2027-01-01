package sqlite

import (
	"errors"

	driver "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// IsBusy reports whether err is SQLite's "database is locked": another writer
// held the write lock past busy_timeout, so the statement changed nothing and
// may succeed when repeated (GitHub #1128). It reads the driver's result code
// (the low byte, so the extended BUSY codes count too), never the text.
// Always false for a Postgres error.
func IsBusy(err error) bool {
	var e *driver.Error
	return errors.As(err, &e) && e.Code()&0xff == sqlite3.SQLITE_BUSY
}
