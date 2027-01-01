package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1381, journey 4: every file of a restored installation was
// unreadable when its artifacts folder had another path, because the database
// records absolute paths. Found at: e2e-lane, and tested there by
// test/e2e/journeys TestBackupRestoredOnAnEmptyMachine. This is the part that
// lane has no example of: an archive made before the marker named the folder.
func TestArchivedArtifactsPath1381(t *testing.T) {
	for name, c := range map[string]struct{ marker, config, want string }{
		"the marker names it":           {"vornik-backup-v1\nartifacts_path: /srv/a/\n", "storage:\n  artifacts_path: /srv/b\n", "/srv/a"},
		"an older archive":              {"vornik-backup-v1\n", "storage:\n  artifacts_path: /srv/b\n", "/srv/b"},
		"the alias wins, as in Load":    {"vornik-backup-v1\n", "storage:\n  artifacts_path: /srv/b\nartifacts:\n  artifacts_path: /srv/c\n", "/srv/c"},
		"a path from the environment":   {"vornik-backup-v1\n", "storage:\n  artifacts_path: ${DATA}/artifacts\n", ""},
		"a relative path":               {"vornik-backup-v1\nartifacts_path: ./artifacts\n", "storage: {}\n", ""},
		"neither the marker nor a file": {"vornik-backup-v1\n", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "VORNIK_BACKUP"), []byte(c.marker), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.config != "" {
				if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(c.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := archivedArtifactsPath(dir); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// A quote in a folder's name must not end the SQL literal.
func TestMoveArtifactsSQL1381_QuotesThePaths(t *testing.T) {
	sql := moveArtifactsSQL("/home/o'neil/a", "/srv/$vornik_move$/b")
	if !strings.Contains(sql, `'/home/o''neil/a/'`) || strings.Contains(sql, "'/home/o'neil") {
		t.Errorf("the quote is not doubled:\n%s", sql)
	}
	if strings.Contains(sql, "DO $vornik_move$ ") || !strings.Contains(sql, `'/srv/$vornik_move$/b/'`) {
		t.Errorf("the folder's name ends the statement's body:\n%s", sql)
	}
}

func TestMoveArtifactsSQL1381_WritesJSONAsPostgreSQLDoes(t *testing.T) {
	if sql := moveArtifactsSQL("/srv/a&b", "/srv/c"); !strings.Contains(sql, `'"/srv/a&b/'`) {
		t.Errorf("a folder with & is not found in the JSON columns:\n%s", sql)
	}
}
