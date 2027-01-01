package featuredoctor

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"vornik.io/vornik/internal/atomicfile"
)

// backupConfig writes a timestamped copy of the file at path and returns the
// backup path.  The backup filename is "<base>.<timestamp>.bak" where timestamp is
// formatted as RFC3339 with colons replaced by dashes for filesystem safety.
//
// For a heavier, archive-level backup that wraps the full vornik config tree,
// use `vornikctl backup` instead.
func backupConfig(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("backup: read %s: %w", path, err)
	}

	ts := time.Now().UTC().Format("20060102T150405Z")
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	backupPath, err := atomicfile.WriteNew(func(n int) string {
		if n == 1 {
			return filepath.Join(dir, base+"."+ts+".bak")
		}
		return filepath.Join(dir, fmt.Sprintf("%s.%s-%d.bak", base, ts, n))
	}, data, 0o600)
	if err != nil {
		return "", fmt.Errorf("backup: write beside %s: %w", path, err)
	}
	return backupPath, nil
}
