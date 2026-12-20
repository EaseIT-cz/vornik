package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/filelock"
	"vornik.io/vornik/internal/retention"
)

// The scheduled backup (GitHub #1203; https://docs.vornik.io
// 2026-12-20-scheduled-backups-design.md §4): what the installer's daily timer
// runs. One run at a time (a non-blocking lock in the backup directory);
// staging under <dir>/tmp, not TMPDIR; a restorable archive written as a
// .partial file, checked, renamed into place, and only then the oldest
// vornik-scheduled-*.tgz beyond keep pruned. A manual archive is never pruned.

// scheduledArchiveWriter writes the archive; a test seam, so the run's
// locking, checking and pruning are tested without a database.
var scheduledArchiveWriter = func(cfg *config.Config, configPath, outPath, stagingParent string) error {
	return writeBackupArchive(cfg, configPath, outPath, stagingParent, true, false)
}

// scheduledLockWait bounds only the wait to take the lock: a run refuses
// rather than queue behind another, since a run takes minutes. Once the lock
// is held, the run itself has no deadline (filelock.WithExclusiveContext uses
// the context only while waiting).
const scheduledLockWait = 2 * time.Second

func runScheduledBackup(out io.Writer, cfg *config.Config, configPath string, now time.Time) error {
	p, err := retention.ScheduledBackupFromConfig(cfg.Retention).Resolved()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return fmt.Errorf("create the backup directory: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), scheduledLockWait)
	defer cancel()
	err = filelock.WithExclusiveContext(ctx, filepath.Join(p.Dir, ".lock"), func() error {
		return scheduledRun(out, cfg, configPath, p, now)
	})
	if errors.Is(err, filelock.ErrLockBusy) {
		return fmt.Errorf("another scheduled backup is running (%s is locked); nothing was changed", filepath.Join(p.Dir, ".lock"))
	}
	return err
}

func scheduledRun(out io.Writer, cfg *config.Config, configPath string, p retention.ScheduledBackupPolicy, now time.Time) error {
	tmp := filepath.Join(p.Dir, "tmp")
	if err := os.RemoveAll(tmp); err != nil {
		return fmt.Errorf("clear %s: %w", tmp, err)
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	name, err := retention.ScheduledArchiveName(p.Dir, now)
	if err != nil {
		return err
	}
	partial := filepath.Join(tmp, name+".partial")
	if err := scheduledArchiveWriter(cfg, configPath, partial, tmp); err != nil {
		return fmt.Errorf("write the archive: %w", err)
	}
	if err := verifyBackupArchive(partial); err != nil {
		return fmt.Errorf("the new archive failed its check, so nothing was pruned: %w", err)
	}
	final := filepath.Join(p.Dir, name)
	if err := os.Rename(partial, final); err != nil {
		return fmt.Errorf("move the archive into place: %w", err)
	}
	deleted, err := retention.PruneScheduledBackups(p.Dir, p.Keep, name)
	if err != nil {
		return fmt.Errorf("the archive %s is written; pruning failed: %w", final, err)
	}
	kept, _ := retention.ScheduledArchives(p.Dir)
	_, _ = fmt.Fprintf(out, "scheduled backup written: %s (%d bytes); %d kept, %d pruned (keep %d)\n",
		final, fileSize(final), len(kept), len(deleted), p.Keep)
	return nil
}

// verifyBackupArchive reads the whole archive: it must not be empty, its gzip
// stream must read to the end, and it must hold the VORNIK_BACKUP marker and
// db.sql.
func verifyBackupArchive(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || st.Size() == 0 {
		return errors.New("the archive is empty")
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("not a gzip stream: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	var marker, dump bool
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("the archive is truncated or damaged: %w", err)
		}
		switch filepath.Clean(h.Name) {
		case "VORNIK_BACKUP":
			marker = true
		case "db.sql":
			dump = true
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return fmt.Errorf("the archive is truncated or damaged: %w", err)
		}
	}
	if !marker || !dump {
		return fmt.Errorf("the archive lacks the VORNIK_BACKUP marker or db.sql (marker %t, dump %t)", marker, dump)
	}
	return nil
}
