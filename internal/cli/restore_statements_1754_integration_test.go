//go:build integration

package cli

// GitHub #1754: an archive's SQL ran as it was. As a superuser, COPY ... TO
// PROGRAM in it ran a command on the database server.
//
// Found at: review (security audit #1697), observed at integration.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lib/pq"

	"vornik.io/vornik/internal/config"
)

// changed1754 is archive with sql added at the end of its dump.
func changed1754(t *testing.T, archive, sql string) string {
	t.Helper()
	dir := t.TempDir()
	if err := untarGz(archive, dir); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "db.sql"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(sql); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "changed.tgz")
	if err := tarGzDir(dir, out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRestoreRefusesProgramsAndForeignExtensions_1754(t *testing.T) {
	role, db := bootstrapShapedDB(t)
	// Rows that hold the very words: a real backup with them restores.
	if _, err := db.Exec(`CREATE TABLE t1754 (v text);
		INSERT INTO t1754 VALUES (E'COPY a TO PROGRAM ''id'';\nCREATE EXTENSION plpython3u;')`); err != nil {
		t.Fatal(err)
	}
	// restore asks the database itself now, also with --clean: a password that
	// needs escaping still works.
	role.Password = `a b'c\d`
	if _, err := db.Exec(`ALTER ROLE ` + role.User + ` PASSWORD ` + pq.QuoteLiteral(role.Password)); err != nil {
		t.Fatal(err)
	}
	archive := backup864(t, role)

	super := dbcovDBConfig(t)
	super.Name = role.Name
	restore := func(as config.DatabaseConfig, archive string) (string, error) {
		dbcovWriteConfig(t, as)
		return restore864(t, archive)
	}
	const warning = "is a PostgreSQL superuser"

	if _, err := db.Exec(`INSERT INTO t1754 VALUES ('after the backup')`); err != nil {
		t.Fatal(err)
	}
	for want, sql := range map[string]string{
		"TO PROGRAM":   "\nCOPY (SELECT 1) TO PROGRAM 'cat >/dev/null';\n",
		"FROM PROGRAM": "\nCOPY t1754 FROM PROGRAM 'echo planted';\n",
		"EXTENSION":    "\nCREATE EXTENSION hstore;\n",
	} {
		out, err := restore(super, changed1754(t, archive, sql))
		if err == nil || !strings.Contains(err.Error(), "Nothing was changed") || !strings.Contains(err.Error(), "of db.sql") {
			t.Errorf("%s: err %v\n%s", want, err, out)
		}
		if got := count864(t, db, `SELECT count(*) FROM t1754`); got != 2 {
			t.Fatalf("%s: %d rows, want the 2 that were there", want, got)
		}
	}

	out, err := restore(role, archive)
	if err != nil {
		t.Fatalf("a real backup whose rows hold the words: %v\n%s", err, out)
	}
	if strings.Contains(out, warning) {
		t.Errorf("an ordinary role is warned about:\n%s", out)
	}
	if got := count864(t, db, `SELECT count(*) FROM t1754`); got != 1 {
		t.Errorf("%d rows after the restore, want the backup's 1", got)
	}

	// An extension that the administrator added is in the backup, and is no
	// reason to refuse it where the database has the extension.
	admin := openDB(t, &super)
	if _, err := admin.Exec(`CREATE EXTENSION hstore`); err != nil {
		t.Fatal(err)
	}
	own := backup864(t, role)
	if out, err := restore(role, own); err != nil {
		t.Errorf("a backup with the administrator's extension: %v\n%s", err, out)
	}

	out, err = restore(super, archive)
	if err != nil {
		t.Fatalf("the superuser's restore: %v\n%s", err, out)
	}
	if !strings.Contains(out, fmt.Sprintf("%q %s", super.User, warning)) {
		t.Errorf("the superuser is not warned:\n%s", out)
	}
}
