package api

import (
	"context"
	"fmt"
	"strings"
)

// checkPostgresCollation reports databases whose recorded collation version
// differs from the one the running Postgres provides (GitHub #1194; postgres
// image pin design §2.4). That happens when the server's image moves to a
// newer glibc under an existing data directory: text indexes built under the
// old sort order can return wrong results until they are rebuilt. It reads
// catalog rows only, and says how many databases it examined.
func (h *DoctorHandlers) checkPostgresCollation(ctx context.Context) DoctorCheck {
	const name = "postgres_collation"
	if h.db == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no database handle; collation versions not examined"}
	}
	// The driver, from the handle itself: the daemon config is not always
	// captured (doctor design, Extension 2026-09-04 E2: a check that cannot
	// run says the driver is why, never a driver error).
	if (h.dbCreds.known && h.dbCreds.driver == "sqlite") || strings.Contains(strings.ToLower(fmt.Sprintf("%T", h.db.Driver())), "sqlite") {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "driver sqlite has no collation versions"}
	}
	rows, err := h.db.QueryContext(ctx, `
		SELECT datname,
		       COALESCE(datcollversion, ''),
		       COALESCE(pg_database_collation_actual_version(oid), '')
		  FROM pg_database
		 WHERE datallowconn
		 ORDER BY datname`)
	if err != nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "collation versions not examined: " + err.Error()}
	}
	defer func() { _ = rows.Close() }()
	examined := 0
	var mismatched []string
	for rows.Next() {
		var db, recorded, actual string
		if err := rows.Scan(&db, &recorded, &actual); err != nil {
			return DoctorCheck{Name: name, Status: "SKIPPED", Message: "collation versions not examined: " + err.Error()}
		}
		examined++
		if recorded != "" && actual != "" && recorded != actual {
			mismatched = append(mismatched, fmt.Sprintf("%s: recorded %s, the server provides %s", db, recorded, actual))
		}
	}
	if err := rows.Err(); err != nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "collation versions not examined: " + err.Error()}
	}
	if len(mismatched) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("%d database(s) examined; every recorded collation version matches the server", examined)}
	}
	return DoctorCheck{
		Name:   name,
		Status: "WARNING",
		Message: fmt.Sprintf("%d of %d database(s) have a collation version the server no longer provides: text indexes may return wrong results until rebuilt. "+
			"On a quickstart install run vornik-update.sh (it rebuilds them); otherwise rebuild the indexes on the default collation, then ALTER DATABASE <name> REFRESH COLLATION VERSION: %s",
			len(mismatched), examined, strings.Join(firstN(mismatched, 3), "; ")),
		Items: mismatched,
	}
}
