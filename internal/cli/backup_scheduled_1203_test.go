package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/filelock"
)

// GitHub #1203 (found at production, 2026-12-20: the host had no scheduled
// backup; the newest full one was eight days old). Lower because: the
// production observation was the absence of any scheduled run; these tests
// drive the scheduled run itself (lock, staging, check, rename, prune) with
// the archive writer stubbed, since the dump needs a database.

func scheduledCfg(dir string, keep int) *config.Config {
	cfg := &config.Config{}
	cfg.Retention.BackupDir = dir
	cfg.Retention.BackupKeep = keep
	return cfg
}

// stubWriter writes a small, valid archive (marker + db.sql), or garbage.
func stubWriter(t *testing.T, valid bool) func() {
	t.Helper()
	prev := scheduledArchiveWriter
	scheduledArchiveWriter = func(_ *config.Config, _, outPath, stagingParent string) error {
		if !valid {
			return os.WriteFile(outPath, []byte("not a gzip stream"), 0o600)
		}
		st, err := os.MkdirTemp(stagingParent, "stage-*")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(st, "VORNIK_BACKUP"), []byte("vornik-backup-v1\n"), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(st, "db.sql"), []byte("-- dump\n"), 0o600); err != nil {
			return err
		}
		if err := createPrivateFile(outPath); err != nil {
			return err
		}
		return tarGzDir(st, outPath)
	}
	return func() { scheduledArchiveWriter = prev }
}

func TestScheduledBackup_WritesChecksAndPrunes_1203(t *testing.T) {
	defer stubWriter(t, true)()
	dir := t.TempDir()
	for _, n := range []string{"vornik-scheduled-20261218T033000Z.tgz", "vornik-scheduled-20261219T033000Z.tgz", "vornik-backup-20261210-120000.tgz"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tmp", "leftover.partial"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	now := time.Date(2026, 12, 20, 3, 30, 0, 0, time.UTC)
	if err := runScheduledBackup(&out, scheduledCfg(dir, 2), "", now); err != nil {
		t.Fatal(err)
	}
	newName := filepath.Join(dir, "vornik-scheduled-20261220T033000Z.tgz")
	st, err := os.Stat(newName)
	if err != nil {
		t.Fatalf("the new archive is missing: %v (%s)", err, out.String())
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("archive mode %v, want 0600", st.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, "vornik-scheduled-20261218T033000Z.tgz")); err == nil {
		t.Error("the oldest scheduled archive beyond keep 2 was not pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "vornik-scheduled-20261219T033000Z.tgz")); err != nil {
		t.Error("the newest older scheduled archive was pruned; keep 2 keeps it")
	}
	if _, err := os.Stat(filepath.Join(dir, "vornik-backup-20261210-120000.tgz")); err != nil {
		t.Error("a manual backup was pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "tmp")); err == nil {
		t.Error("tmp/ was left behind")
	}
	if !strings.Contains(out.String(), "2 kept, 1 pruned (keep 2)") {
		t.Errorf("summary %q lacks the counts", out.String())
	}
}

func TestScheduledBackup_FailedCheckPrunesNothing_1203(t *testing.T) {
	defer stubWriter(t, false)()
	dir := t.TempDir()
	for _, n := range []string{"vornik-scheduled-20261218T033000Z.tgz", "vornik-scheduled-20261219T033000Z.tgz"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := runScheduledBackup(&bytes.Buffer{}, scheduledCfg(dir, 2), "", time.Date(2026, 12, 20, 3, 30, 0, 0, time.UTC))
	if err == nil || !strings.Contains(err.Error(), "nothing was pruned") {
		t.Fatalf("got %v, want the failed-check error", err)
	}
	entries, _ := os.ReadDir(dir)
	var ns []string
	for _, e := range entries {
		if e.Name() != ".lock" { // the lock file stays by design
			ns = append(ns, e.Name())
		}
	}
	if len(ns) != 2 {
		t.Errorf("directory holds %v; the bad archive must be gone and both old ones kept", ns)
	}
}

func TestScheduledBackup_SecondRunRefusesWhileLocked_1203(t *testing.T) {
	defer stubWriter(t, true)()
	dir := t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- filelock.WithExclusiveContext(context.Background(), filepath.Join(dir, ".lock"), func() error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started
	err := runScheduledBackup(&bytes.Buffer{}, scheduledCfg(dir, 2), "", time.Now())
	close(release)
	<-done
	if err == nil || !strings.Contains(err.Error(), "another scheduled backup is running") {
		t.Fatalf("got %v, want the lock refusal", err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "vornik-scheduled-*"))
	if len(matches) != 0 {
		t.Errorf("a refused run wrote %v", matches)
	}
}

func TestScheduledBackup_RefusesKeepBelowTwo_1203(t *testing.T) {
	defer stubWriter(t, true)()
	if err := runScheduledBackup(&bytes.Buffer{}, scheduledCfg(t.TempDir(), 1), "", time.Now()); err == nil {
		t.Fatal("keep 1 accepted")
	}
}
