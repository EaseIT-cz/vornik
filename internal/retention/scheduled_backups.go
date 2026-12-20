package retention

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// Scheduled backups (GitHub #1203; https://docs.vornik.io
// 2026-12-20-scheduled-backups-design.md §4). `vornikctl backup --scheduled`
// writes vornik-scheduled-<UTC>.tgz into the backup directory and prunes the
// oldest beyond Keep. Only that name is ever pruned, so an operator's manual
// archive (vornik-backup-*.tgz, or any other name) is never touched.

const (
	// DefaultScheduledBackupKeep is how many scheduled archives are kept.
	DefaultScheduledBackupKeep = 7
	// MinScheduledBackupKeep is the smallest keep: one archive alone may be
	// the bad one.
	MinScheduledBackupKeep = 2
	// ScheduledBackupStamp is the UTC timestamp layout in an archive's name.
	ScheduledBackupStamp = "20060102T150405Z"
)

// scheduledName matches vornik-scheduled-<stamp>.tgz and its -N suffixed
// form (two runs in one second).
var scheduledName = regexp.MustCompile(`^vornik-scheduled-(\d{8}T\d{6}Z)(?:-(\d+))?\.tgz$`)

// ScheduledBackupPolicy is where scheduled archives go and how many are kept.
type ScheduledBackupPolicy struct {
	// Dir holds the archives; empty → ~/vornik-backups.
	Dir string
	// Keep is the most archives kept; 0 → DefaultScheduledBackupKeep, at
	// least MinScheduledBackupKeep.
	Keep int
}

// Resolved fills the defaults and refuses a keep below the minimum.
func (p ScheduledBackupPolicy) Resolved() (ScheduledBackupPolicy, error) {
	if p.Keep == 0 {
		p.Keep = DefaultScheduledBackupKeep
	}
	if p.Keep < MinScheduledBackupKeep {
		return p, fmt.Errorf("retention.backup_keep is %d; it must be at least %d", p.Keep, MinScheduledBackupKeep)
	}
	if p.Dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return p, fmt.Errorf("resolve the backup directory: %w", err)
		}
		p.Dir = filepath.Join(home, "vornik-backups")
	}
	return p, nil
}

// ScheduledArchive is one scheduled archive in the backup directory.
type ScheduledArchive struct {
	Name    string
	Path    string
	Size    int64
	ModTime time.Time
	stamp   string
	suffix  int
}

// ScheduledArchives lists the scheduled archives at the top level of dir,
// oldest first (by the timestamp in the name, then the suffix).
func ScheduledArchives(dir string) ([]ScheduledArchive, error) {
	es, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []ScheduledArchive
	for _, e := range es {
		m := scheduledName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		suffix := 1
		if m[2] != "" {
			suffix, _ = strconv.Atoi(m[2])
		}
		out = append(out, ScheduledArchive{Name: e.Name(), Path: filepath.Join(dir, e.Name()),
			Size: info.Size(), ModTime: info.ModTime(), stamp: m[1], suffix: suffix})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].stamp != out[j].stamp {
			return out[i].stamp < out[j].stamp
		}
		return out[i].suffix < out[j].suffix
	})
	return out, nil
}

// ScheduledArchiveName is the name for an archive written at now: an existing
// archive of the same second is never overwritten; the name takes -2, -3 and
// so on. A stat error other than "does not exist" is returned, not looped on.
func ScheduledArchiveName(dir string, now time.Time) (string, error) {
	stamp := now.UTC().Format(ScheduledBackupStamp)
	name := "vornik-scheduled-" + stamp + ".tgz"
	for n := 2; n < 1000; n++ {
		_, err := os.Lstat(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			return name, nil
		}
		if err != nil {
			return "", fmt.Errorf("check %s: %w", name, err)
		}
		name = fmt.Sprintf("vornik-scheduled-%s-%d.tgz", stamp, n)
	}
	return "", fmt.Errorf("999 archives already named for %s", stamp)
}

// PruneScheduledBackups deletes the oldest scheduled archives at the top level
// of dir beyond keep, never the one named justWritten (kept even if a clock
// step made it sort oldest). It returns the names deleted.
func PruneScheduledBackups(dir string, keep int, justWritten string) ([]string, error) {
	if keep < MinScheduledBackupKeep {
		return nil, fmt.Errorf("keep %d is below the minimum %d", keep, MinScheduledBackupKeep)
	}
	as, err := ScheduledArchives(dir)
	if err != nil {
		return nil, err
	}
	var others []ScheduledArchive
	for _, a := range as {
		if a.Name != justWritten {
			others = append(others, a)
		}
	}
	// The just-written archive takes one of the keep slots.
	room := keep - 1
	if len(as) == len(others) {
		room = keep
	}
	var deleted []string
	for i := 0; i < len(others)-room; i++ {
		if err := os.Remove(others[i].Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return deleted, err
		}
		deleted = append(deleted, others[i].Name)
	}
	return deleted, nil
}
