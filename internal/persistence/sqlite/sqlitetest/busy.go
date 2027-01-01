package sqlitetest

import (
	"context"
	"testing"
)

// BusyError returns a genuine SQLITE_BUSY from the driver, made without
// waiting: one connection holds the write lock while a second, its
// busy_timeout at 0, tries to write. Tests inject it where a stalled disk
// would produce it (GitHub #1128, #1286).
func BusyError(t testing.TB) error {
	t.Helper()
	ctx := context.Background()
	db := File(t, "busy.db")
	holder, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("busy error: open the lock holder: %v", err)
	}
	defer func() { _ = holder.Close() }()
	waiter, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("busy error: open the waiter: %v", err)
	}
	defer func() { _ = waiter.Close() }()
	if _, err := waiter.ExecContext(ctx, "PRAGMA busy_timeout = 0"); err != nil {
		t.Fatalf("busy error: clear the timeout: %v", err)
	}
	if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("busy error: take the write lock: %v", err)
	}
	defer func() { _, _ = holder.ExecContext(ctx, "ROLLBACK") }()
	_, err = waiter.ExecContext(ctx, "BEGIN IMMEDIATE")
	if err == nil {
		t.Fatal("busy error: the second writer got the lock")
	}
	return err
}
