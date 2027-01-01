package hostdoctor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/retention"
)

// GitHub #1203 (found at production, 2026-12-20: no doctor check reported
// that the host's newest full backup was eight days old). Lower because: the
// production observation was an operator's question; this test drives the
// check itself over real files.

func backupFixture(t *testing.T, ages ...time.Duration) (string, time.Time) {
	t.Helper()
	dir := t.TempDir()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for i, a := range ages {
		n := filepath.Join(dir, "vornik-scheduled-"+now.Add(-a).Format(retention.ScheduledBackupStamp)+".tgz")
		if err := os.WriteFile(n, make([]byte, 1024*(i+1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(n, now.Add(-a), now.Add(-a)); err != nil {
			t.Fatal(err)
		}
	}
	return dir, now
}

func unitDir(t *testing.T, timer, enabled bool) string {
	t.Helper()
	d := t.TempDir()
	if timer {
		if err := os.WriteFile(filepath.Join(d, "vornik-backup.timer"), []byte("[Timer]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if enabled {
		if err := os.MkdirAll(filepath.Join(d, "timers.target.wants"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(d, "vornik-backup.timer"), filepath.Join(d, "timers.target.wants", "vornik-backup.timer")); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func runBackupsCheck(dir, units string, now time.Time) Check {
	h := (&Checker{}).WithScheduledBackups(retention.ScheduledBackupPolicy{Dir: dir})
	h.nowFunc = func() time.Time { return now }
	h.backupUnitDir = units
	return h.checkBackups(context.Background())
}

func TestBackupsCheck_1203(t *testing.T) {
	fresh, now := backupFixture(t, 30*time.Hour, 6*time.Hour)
	stale, _ := backupFixture(t, 50*time.Hour, 30*time.Hour)
	empty, _ := backupFixture(t)
	enabled := unitDir(t, true, true)
	disabled := unitDir(t, true, false)
	notVisible := filepath.Join(t.TempDir(), "no-systemd")

	cases := []struct {
		name, dir, units, status string
		mustSay                  []string
	}{
		{"fresh, timer on", fresh, enabled, "OK", []string{"newest scheduled backup 6h0m0s old", "2 scheduled archive(s) examined"}},
		{"stale, timer on", stale, enabled, "WARNING", []string{"30h0m0s old", "2 scheduled archive(s) examined"}},
		{"none, timer on", empty, enabled, "WARNING", []string{"no scheduled backup found", "0 scheduled archive(s) examined"}},
		{"stale, timer not visible", stale, notVisible, "WARNING", []string{"not visible"}},
		{"turned off", stale, disabled, "OK", []string{"turned off", "2 scheduled archive(s) examined"}},
	}
	for _, tc := range cases {
		c := runBackupsCheck(tc.dir, tc.units, now)
		if c.Status != tc.status {
			t.Errorf("%s: status %s, want %s (%s)", tc.name, c.Status, tc.status, c.Message)
		}
		for _, s := range tc.mustSay {
			if !strings.Contains(c.Message, s) {
				t.Errorf("%s: message %q lacks %q", tc.name, c.Message, s)
			}
		}
	}
}

// GitHub #944 (found at e2e-lane, a new install in a VM): before the timer's
// first run at 03:30 the row warned, though nothing was wrong. Tested at the
// check, over real files; CI installs no VM.
func TestBackupsCheck_NewInstallWaitsForTheFirstRun_944(t *testing.T) {
	dir, _ := backupFixture(t)
	units := unitDir(t, true, true) // the link is made now
	for _, tc := range []struct {
		age    time.Duration
		status string
	}{{time.Hour, "OK"}, {27 * time.Hour, "WARNING"}} {
		c := runBackupsCheck(dir, units, time.Now().Add(tc.age))
		if c.Status != tc.status || !strings.Contains(c.Message, "vornikctl backup --scheduled") || !strings.Contains(c.Message, "0 scheduled archive(s) examined") {
			t.Errorf("timer on for %s: %s %q, want %s and the command", tc.age, c.Status, c.Message, tc.status)
		}
	}
}

func TestBackupsCheck_UnreadableDirIsSkipped_1203(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := runBackupsCheck(notADir, unitDir(t, true, true), time.Now())
	if c.Status != "SKIPPED" || !strings.Contains(c.Message, "not examined") {
		t.Errorf("got %s %q, want SKIPPED with 'not examined'", c.Status, c.Message)
	}
}
