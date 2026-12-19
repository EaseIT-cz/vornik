package architecture

// GitHub #1150 D1-F7 (the 2026.12.4 audit): sqlite.FixtureConfig commits
// without fsync (NoSync, GitHub #1098) and is exported from a non-test file,
// because package sqlitetest, test support in a non-test file, needs it. The
// daemon's own path (storage.go's sqliteConfig) leaves NoSync false. This law
// keeps it so: no non-test Go file outside internal/persistence/sqlite (and
// its sqlitetest) calls sqlite.FixtureConfig or sqlite.DefaultConfig, or sets
// NoSync.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/testutil/repowalk"
)

// noSyncOffence names what in src would turn fsync off in daemon code, or "".
func noSyncOffence(src string) string {
	for _, s := range []string{"sqlite.FixtureConfig(", "sqlite.DefaultConfig(", "NoSync:"} {
		if strings.Contains(src, s) {
			return s
		}
	}
	return ""
}

func TestSQLiteNoSyncStaysInTests_1150(t *testing.T) {
	// The detector itself, so a broken matcher cannot pass the law silently.
	for src, want := range map[string]bool{
		"cfg := sqlite.FixtureConfig(p)":            true,
		"c := sqlite.Config{Path: p, NoSync: true}": true,
		"cfg := sqliteConfig(p)":                    false,
	} {
		if got := noSyncOffence(src) != ""; got != want {
			t.Fatalf("noSyncOffence(%q) = %v, want %v", src, got, want)
		}
	}

	root := moduleRoot(t)
	examined := 0
	var bad []string
	for _, top := range []string{"internal", "cmd"} {
		walkRoot := filepath.Join(root, top)
		err := filepath.WalkDir(walkRoot, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if repowalk.SkipDir(walkRoot, p, d.Name(), "testdata") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "internal/persistence/sqlite/") || strings.HasPrefix(rel, "internal/architecture/") {
				return nil
			}
			examined++
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			if what := noSyncOffence(string(b)); what != "" {
				bad = append(bad, rel+" ("+what+")")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if examined < 100 {
		t.Fatalf("examined only %d files; the walk is broken", examined)
	}
	for _, b := range bad {
		t.Errorf("%s: daemon code must not turn SQLite fsync off; open through storage.go's config, and tests through sqlitetest", b)
	}
	t.Logf("examined %d non-test Go files outside internal/persistence/sqlite; none turns fsync off", examined)
}
