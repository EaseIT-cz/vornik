package service

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1497 (found at review): SQLite has no reminders, and the doctor
// warned there forever that it "could not read the reminders". Without a
// lister its check is skipped.
func TestReminderLister1497_SQLiteHasNone(t *testing.T) {
	c := &Container{Config: &config.Config{}, repos: &storage.Repositories{Reminders: sqlite.NewReminderRepository(nil)}}
	c.Config.Database.Driver = "sqlite"
	if list := c.reminderLister(); list != nil {
		_, err := list(context.Background(), persistence.ReminderListFilter{})
		t.Fatalf("SQLite has a lister, and it answers: %v", err)
	}
	c.Config.Database.Driver = "postgres"
	if c.reminderLister() == nil {
		t.Fatal("PostgreSQL has no lister")
	}
}
