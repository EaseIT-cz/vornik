package featuredoctor

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestBackupRestoreRoundTrip verifies that backupConfig writes a timestamped
// copy of the target file and that restoreConfig reproduces byte-identical
// content at the original path.
func TestBackupRestoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "config.yaml")
	content := []byte("instinct:\n  enabled: true\n")
	if err := os.WriteFile(original, content, 0o600); err != nil {
		t.Fatal(err)
	}

	backupPath, err := backupConfig(original)
	if err != nil {
		t.Fatalf("backupConfig: %v", err)
	}

	// Backup must exist.
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("backup file not found at %s: %v", backupPath, err)
	}

	// Backup name must differ from original.
	if filepath.Base(backupPath) == filepath.Base(original) {
		t.Fatal("backup filename must differ from original")
	}

	// Overwrite the original to simulate a botched write.
	if err := os.WriteFile(original, []byte("bad content\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Restore from backup.
	if err := (&FileConfigWriter{Path: original}).Restore(backupPath); err != nil {
		t.Fatalf("restoreConfig: %v", err)
	}

	// Verify byte-identical restoration.
	got, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatalf("restored content mismatch:\n  want: %q\n  got:  %q", content, got)
	}
}

// TestBackupConfig_MissingSource ensures backupConfig returns an error when
// the source file does not exist.
func TestBackupConfig_MissingSource(t *testing.T) {
	_, err := backupConfig("/nonexistent/path/config.yaml")
	if err == nil {
		t.Fatal("expected error for missing source file")
	}
}

// TestRestoreConfig_MissingBackup ensures restoreConfig returns an error when
// the backup file does not exist.
func TestRestoreConfig_MissingBackup(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.yaml")
	err := (&FileConfigWriter{Path: target}).Restore("/nonexistent/backup.yaml")
	if err == nil {
		t.Fatal("expected error for missing backup file")
	}
}

// TestRestoreConfig_BadTargetDir ensures restoreConfig returns an error when
// the target directory does not exist (CreateTemp will fail).
func TestRestoreConfig_BadTargetDir(t *testing.T) {
	dir := t.TempDir()
	// Write a valid backup file.
	backupPath := filepath.Join(dir, "config.yaml.bak")
	if err := os.WriteFile(backupPath, []byte("data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Target in a non-existent directory.
	target := filepath.Join(dir, "noexist", "config.yaml")
	err := (&FileConfigWriter{Path: target}).Restore(backupPath)
	if err == nil {
		t.Fatal("expected error when target directory does not exist")
	}
}

// TestBackupConfig_UnwritableDir ensures backupConfig returns an error when
// the directory is not writable.
func TestBackupConfig_UnwritableDir(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write anywhere")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(src, []byte("data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Remove write permission from the directory.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) }) //nolint:errcheck
	_, err := backupConfig(src)
	if err == nil {
		t.Fatal("expected error writing backup in non-writable dir")
	}
}

// GitHub #1542: a restore runs after a failed write, so often on a full disk.
// It truncated config.yaml first and could leave it empty. A file that the
// failed write did not change is not touched, and another is replaced whole.
func TestRestore_NeverTruncatesTheConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	w := &FileConfigWriter{Path: path}
	if err := os.WriteFile(path, []byte("a: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup, err := w.Backup()
	if err != nil {
		t.Fatal(err)
	}
	orig := renameFunc
	t.Cleanup(func() { renameFunc = orig })
	renameFunc = func(_, _ string) error { return syscall.ENOSPC }
	if err := w.Restore(backup); err != nil {
		t.Fatalf("an unchanged file needs no write: %v", err)
	}
	if err := os.WriteFile(path, []byte("a: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.Restore(backup); err == nil {
		t.Fatal("the restore did not go through a new file and a rename")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "a: 2\n" {
		t.Fatalf("after a failed restore the config is %q (%v)", got, err)
	}
}

// GitHub #1548: backups are named by the second, and the second one of a
// second replaced the first, so that version was gone.
func TestBackupConfig_TwoInOneSecondAreBothKept(t *testing.T) {
	src := filepath.Join(t.TempDir(), "config.yaml")
	seen := map[string]string{}
	for _, v := range []string{"a: 1", "a: 2", "a: 3"} {
		if err := os.WriteFile(src, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
		b, err := backupConfig(src)
		if err != nil {
			t.Fatal(err)
		}
		seen[b] = v
	}
	for b, v := range seen {
		if got, _ := os.ReadFile(b); string(got) != v {
			t.Errorf("%s holds %q, want %q", b, got, v)
		}
	}
	if len(seen) != 3 {
		t.Errorf("3 backups, %d files", len(seen))
	}
}
