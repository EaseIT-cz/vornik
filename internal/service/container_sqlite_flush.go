package service

import (
	"context"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence/sqlite"
)

// slowFlush is when a sync of the SQLite log is worth a line: until it ends, a
// power loss drops everything since the sync before it.
const slowFlush = 5 * time.Second

// startSQLiteFlushLoop bounds what a power loss drops to about a second of
// commits (GitHub #1349; storage-abstraction design, 2026-12-25). It does
// nothing on Postgres. Shutdown stops it, which syncs once more.
func (c *Container) startSQLiteFlushLoop(ctx context.Context) error {
	if c.backend.Driver != "sqlite" {
		return nil
	}
	failing := false
	stop, err := sqlite.StartFlushLoop(ctx, c.DB, func(took time.Duration, err error) {
		switch {
		case err != nil && !failing:
			c.Logger.Error().Err(err).Msg("sqlite: the last commits could not be put on disk; a power loss would drop them; retrying every second")
		case err == nil && failing:
			c.Logger.Info().Msg("sqlite: commits are put on disk again")
		case err == nil && took > slowFlush:
			c.Logger.Warn().Dur("took", took).Msg("sqlite: the disk was slow; a power loss meanwhile would have dropped the commits since")
		}
		failing = err != nil
	})
	if err != nil {
		return fmt.Errorf("start the sqlite flush loop: %w", err)
	}
	c.stopFlushLoop = stop
	return nil
}
