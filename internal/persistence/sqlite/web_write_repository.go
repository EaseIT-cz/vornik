package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"vornik.io/vornik/internal/persistence"
)

// ErrSQLiteWebWritesUnsupported surfaces from every method of the SQLite
// web-write stub. Supervised web writes need the web_write_actions table,
// which exists only in Postgres migration 132 (GitHub #1783).
var ErrSQLiteWebWritesUnsupported = errors.New(
	"web_write_actions: SQLite backend not supported in v1 (use Postgres)")

// WebWriteRepository is the SQLite stub for persistence.WebWriteRepo and
// persistence.WebWritePendingLister. It implements both so callers that
// type-assert for the listing (the inbox) get the typed sentinel instead
// of a "no such table" error, and the approval handlers degrade to a
// lookup miss instead of a broken query.
type WebWriteRepository struct{ _ *sql.DB }

// NewWebWriteRepository returns the stub. It accepts the DB for symmetry
// with the other SQLite repositories; it never queries it.
func NewWebWriteRepository(_ *sql.DB) *WebWriteRepository { return &WebWriteRepository{} }

// Create is not supported on SQLite.
func (r *WebWriteRepository) Create(context.Context, *persistence.WebWriteAction) error {
	return ErrSQLiteWebWritesUnsupported
}

// Get is not supported on SQLite.
func (r *WebWriteRepository) Get(context.Context, string) (*persistence.WebWriteAction, error) {
	return nil, ErrSQLiteWebWritesUnsupported
}

// Approve is not supported on SQLite.
func (r *WebWriteRepository) Approve(context.Context, string, string, string) error {
	return ErrSQLiteWebWritesUnsupported
}

// CASToSubmitting is not supported on SQLite.
func (r *WebWriteRepository) CASToSubmitting(context.Context, string) (bool, error) {
	return false, ErrSQLiteWebWritesUnsupported
}

// Finalize is not supported on SQLite.
func (r *WebWriteRepository) Finalize(context.Context, string, string) error {
	return ErrSQLiteWebWritesUnsupported
}

// Resolve is not supported on SQLite.
func (r *WebWriteRepository) Resolve(context.Context, string, string) error {
	return ErrSQLiteWebWritesUnsupported
}

// Reject is not supported on SQLite.
func (r *WebWriteRepository) Reject(context.Context, string, string) error {
	return ErrSQLiteWebWritesUnsupported
}

// ListPendingByProject is not supported on SQLite.
func (r *WebWriteRepository) ListPendingByProject(context.Context, []string) ([]*persistence.WebWriteAction, error) {
	return nil, ErrSQLiteWebWritesUnsupported
}
