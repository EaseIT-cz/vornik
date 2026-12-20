package retention

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
)

// GitHub #1203 (found at production, 2026-12-20: a host had no scheduled
// backup, and the newest full one was eight days old). Design:
// https://docs.vornik.io §4.

func touch(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func TestScheduledBackupPolicy_Defaults_1203(t *testing.T) {
	p, err := ScheduledBackupPolicy{}.Resolved()
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	if p.Dir != filepath.Join(home, "vornik-backups") || p.Keep != DefaultScheduledBackupKeep {
		t.Errorf("got %+v, want ~/vornik-backups and keep %d", p, DefaultScheduledBackupKeep)
	}
	if _, err := (ScheduledBackupPolicy{Keep: 1}).Resolved(); err == nil {
		t.Error("keep 1 accepted; the design requires at least 2")
	}
}

func TestScheduledArchiveName_NeverOverwrites_1203(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 21, 3, 30, 5, 0, time.UTC)
	first, err := ScheduledArchiveName(dir, now)
	if err != nil || first != "vornik-scheduled-20261221T033005Z.tgz" {
		t.Fatalf("got %s", first)
	}
	touch(t, dir, first)
	if second, _ := ScheduledArchiveName(dir, now); second != "vornik-scheduled-20261221T033005Z-2.tgz" {
		t.Errorf("two runs in one second: got %s, want the -2 suffix", second)
	}
}

func TestPruneScheduledBackups_1203(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{
		"vornik-scheduled-20261214T033000Z.tgz",
		"vornik-scheduled-20261215T033000Z.tgz",
		"vornik-scheduled-20261216T033000Z.tgz",
		"vornik-scheduled-20261217T033000Z.tgz",
		"vornik-scheduled-20261217T033000Z-2.tgz",
		"vornik-backup-20261210-120000.tgz", // a manual backup: never pruned
		"notes.txt",
		".lock",
	} {
		touch(t, dir, n)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(dir, "tmp"), "vornik-scheduled-20261201T033000Z.tgz") // under tmp/: never pruned

	deleted, err := PruneScheduledBackups(dir, 3, "vornik-scheduled-20261217T033000Z-2.tgz")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(deleted)
	want := []string{"vornik-scheduled-20261214T033000Z.tgz", "vornik-scheduled-20261215T033000Z.tgz"}
	if len(deleted) != 2 || deleted[0] != want[0] || deleted[1] != want[1] {
		t.Errorf("deleted %v, want %v", deleted, want)
	}
	got := names(t, dir)
	for _, keep := range []string{"vornik-backup-20261210-120000.tgz", "notes.txt", ".lock", "tmp",
		"vornik-scheduled-20261216T033000Z.tgz", "vornik-scheduled-20261217T033000Z.tgz", "vornik-scheduled-20261217T033000Z-2.tgz"} {
		found := false
		for _, g := range got {
			found = found || g == keep
		}
		if !found {
			t.Errorf("%s was removed; only scheduled archives beyond keep may go", keep)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "tmp", "vornik-scheduled-20261201T033000Z.tgz")); err != nil {
		t.Error("an archive under tmp/ was pruned")
	}
}

// A clock that stepped backwards names the new archive oldest; the run that
// wrote it still keeps it.
func TestPruneScheduledBackups_KeepsJustWrittenEvenIfOldest_1203(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{
		"vornik-scheduled-20261215T033000Z.tgz",
		"vornik-scheduled-20261216T033000Z.tgz",
		"vornik-scheduled-20261217T033000Z.tgz",
		"vornik-scheduled-20261201T033000Z.tgz", // just written, after a clock step
	} {
		touch(t, dir, n)
	}
	if _, err := PruneScheduledBackups(dir, 2, "vornik-scheduled-20261201T033000Z.tgz"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "vornik-scheduled-20261201T033000Z.tgz")); err != nil {
		t.Error("the archive the run just wrote was pruned")
	}
}

func TestScheduledArchives_ListsNewestLast_1203(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"vornik-scheduled-20261217T033000Z.tgz", "vornik-scheduled-20261215T033000Z.tgz", "vornik-backup-x.tgz"} {
		touch(t, dir, n)
	}
	as, err := ScheduledArchives(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(as) != 2 || as[1].Name != "vornik-scheduled-20261217T033000Z.tgz" {
		t.Errorf("got %+v, want two scheduled archives, newest last", as)
	}
}

func TestScheduledBackupFromConfig_CopiesBothKeys_1203(t *testing.T) {
	rc := config.RetentionConfig{BackupDir: "/srv/b", BackupKeep: 9}
	if p := ScheduledBackupFromConfig(rc); p.Dir != "/srv/b" || p.Keep != 9 {
		t.Errorf("got %+v, want dir /srv/b keep 9", p)
	}
}
