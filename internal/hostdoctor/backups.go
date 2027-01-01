package hostdoctor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"vornik.io/vornik/internal/retention"
)

// backupMaxAge is how old the newest scheduled archive may be: a day plus
// slack for the timer's random delay and a run of a few minutes.
const backupMaxAge = 26 * time.Hour

// WithScheduledBackups sets the scheduled-backup policy the backups check
// reads (from the daemon config's retention.backup_dir and backup_keep).
// Without it the check uses the defaults.
func (h *Checker) WithScheduledBackups(p retention.ScheduledBackupPolicy) *Checker {
	h.scheduledBackups = &p
	return h
}

// timerState is what the unit files on disk say about vornik-backup.timer.
type timerState int

const (
	timerNotVisible timerState = iota // no ~/.config/systemd/user (macOS, a container)
	timerAbsent
	timerDisabled
	timerEnabled
)

// backupTimerState reads the unit files only: it spawns no process.
func backupTimerState(unitDir string) timerState {
	if st, err := os.Stat(unitDir); err != nil || !st.IsDir() {
		return timerNotVisible
	}
	if _, err := os.Stat(filepath.Join(unitDir, "vornik-backup.timer")); err != nil {
		return timerAbsent
	}
	if _, err := os.Lstat(filepath.Join(unitDir, "timers.target.wants", "vornik-backup.timer")); err != nil {
		return timerDisabled
	}
	return timerEnabled
}

// timerEnabledSince is when the timer was enabled: the age of systemd's link.
func timerEnabledSince(unitDir string) (time.Time, bool) {
	st, err := os.Lstat(filepath.Join(unitDir, "timers.target.wants", "vornik-backup.timer"))
	if err != nil {
		return time.Time{}, false
	}
	return st.ModTime(), true
}

// checkBackups reports the scheduled backups (GitHub #1203; scheduled backups
// design §4.3): the newest vornik-scheduled-*.tgz's age, how many are kept and
// their size, and whether the timer is on. Files only; every message says how
// many archives it examined.
func (h *Checker) checkBackups(_ context.Context) Check {
	const name = "backups"
	var p retention.ScheduledBackupPolicy
	if h.scheduledBackups != nil {
		p = *h.scheduledBackups
	}
	p, err := p.Resolved()
	if err != nil {
		return Check{Name: name, Status: "WARNING", Message: "scheduled backups: " + err.Error()}
	}
	now := time.Now()
	if h.nowFunc != nil {
		now = h.nowFunc()
	}
	unitDir := h.backupUnitDir
	if unitDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			unitDir = filepath.Join(home, ".config", "systemd", "user")
		}
	}
	timer := backupTimerState(unitDir)

	as, err := retention.ScheduledArchives(p.Dir)
	if err != nil && !os.IsNotExist(err) {
		return Check{Name: name, Status: "SKIPPED", Message: fmt.Sprintf("scheduled backups not examined: %s cannot be read (%v)", p.Dir, err)}
	}
	var total int64
	for _, a := range as {
		total += a.Size
	}
	examined := fmt.Sprintf("%d scheduled archive(s) examined in %s", len(as), p.Dir)

	if timer == timerDisabled {
		msg := "scheduled backups are turned off (vornik-backup.timer is disabled); " + examined
		if len(as) > 0 {
			msg += fmt.Sprintf(", the newest %s old", age(now, as[len(as)-1].ModTime))
		}
		return Check{Name: name, Status: "OK", Message: msg}
	}
	if len(as) == 0 {
		// A new install has no archive until the timer's first run. After
		// backupMaxAge that run is overdue, and the row warns.
		if since, ok := timerEnabledSince(unitDir); ok && !since.After(now) && now.Sub(since) <= backupMaxAge {
			return Check{Name: name, Status: "OK", Message: "no scheduled backup yet: the daily timer was turned on " + age(now, since) +
				" ago and makes the first one within a day (`vornikctl backup --scheduled` makes one now); " + examined}
		}
		return Check{Name: name, Status: "WARNING", Message: "no scheduled backup found: " + examined + timerNote(timer) + noBackupHelp(timer)}
	}
	newest := as[len(as)-1]
	if d := now.Sub(newest.ModTime); d > backupMaxAge {
		return Check{Name: name, Status: "WARNING", Message: fmt.Sprintf("the newest scheduled backup is %s old (more than %s): %s%s",
			age(now, newest.ModTime), backupMaxAge, examined, timerNote(timer))}
	}
	return Check{Name: name, Status: "OK", Message: fmt.Sprintf("newest scheduled backup %s old, %s; %s, %s in all (keep %d)%s",
		age(now, newest.ModTime), sizeLabel(newest.Size), examined, sizeLabel(total), p.Keep, timerNote(timer))}
}

// noBackupHelp says what to do when an enabled timer has made no archive.
func noBackupHelp(t timerState) string {
	if t != timerEnabled {
		return ""
	}
	return ". The daily timer is on but has made none: see why with `journalctl --user -u vornik-backup.service`, and make one now with `vornikctl backup --scheduled`"
}

func timerNote(t timerState) string {
	switch t {
	case timerAbsent:
		return "; vornik-backup.timer is not installed (run the installer, or schedule `vornikctl backup --scheduled` yourself)"
	case timerNotVisible:
		return "; the timer's state is not visible here (no systemd user units)"
	}
	return ""
}

func age(now, t time.Time) string {
	d := now.Sub(t).Round(time.Minute)
	if d >= 48*time.Hour {
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
	return d.String()
}

func sizeLabel(n int64) string {
	const gb = 1 << 30
	if n >= gb {
		return fmt.Sprintf("%.1f GB", float64(n)/gb)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}
