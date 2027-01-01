package sqlite

import (
	"database/sql"
	"time"

	"vornik.io/vornik/internal/persistence/subjectstore"
)

// The GDPR data-subject store, the rights ledger and the Art 18 restriction
// record on SQLite (GitHub #355, 2026-10-13). The implementation is the shared
// subjectstore.Repository — the same one Postgres runs — with this dialect.
//
// see LLD § https://docs.vornik.io §4.19

// SubjectStoreDialect is the SQLite side of subjectstore.Dialect: timestamps in
// the one fixed-width text form (sqliteTime / sqlTime, the 2026-10-01 timestamp
// design), the identity repository's error mapping, and no embedding cache or
// stored channel sessions — this driver has neither.
func SubjectStoreDialect() subjectstore.Dialect {
	return subjectstore.Dialect{
		Name:     "sqlite",
		BindTime: func(t time.Time) any { return sqliteTime(t) },
		ParseTime: func(src any) (time.Time, error) {
			var v sqlTime
			err := v.Scan(src)
			return v.Time, err
		},
		MapErr:          mapIdentityDBError,
		EmbedCacheKey:   nil,
		ChannelSessions: false,
		// No blackbox_trace_cache table on SQLite; an erasure reports the
		// eviction "not applicable" (Art 17 design §15.12).
		TraceCache: false,
		// Transcript erasure, slice 5d-1 (Art 17 design §15.14).
		NullSafeEq: "IS",
		Flush:      Flush,
	}
}

// NewDataSubjectRepository builds the shared repository over a SQLite handle.
func NewDataSubjectRepository(db *sql.DB) *subjectstore.Repository {
	return subjectstore.New(db, SubjectStoreDialect())
}

// NewIncidentRepository builds the shared Art 33/34 breach ledger over a SQLite
// handle (GitHub #475; GDPR design §4.21).
func NewIncidentRepository(db *sql.DB) *subjectstore.IncidentRepository {
	return subjectstore.NewIncidentRepository(db, SubjectStoreDialect())
}
