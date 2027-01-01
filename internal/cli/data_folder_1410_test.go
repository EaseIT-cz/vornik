//go:build unix

package cli

// GitHub #1410: as root, backup and restore used the folders that the config
// names although the service user owns them, and on a package install owns the
// config too. Found at: review (would be observed at e2e-lane, a root restore
// on a package install). Regression test at: unit. Lower because no lane runs
// a restore as root on a package install; the user here is the service user,
// and only the check for root is a seam.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func asRoot1410(t *testing.T) *[]chownCall {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("NOT EXAMINED: needs a user that is not root")
	}
	return withRestoreSeams(t, 0)
}

// A folder of root's that every system has. Not /usr/share: on GitHub's own
// runners everybody may write there (Community release of 2027-01-01).
const rootsFolder = "/usr/bin"

func TestDataFolder1410_ALinkOutOfTheUsersFolderIsNotFollowed(t *testing.T) {
	calls := asRoot1410(t)
	src, _, dst := restoreFixture(t)
	if err := os.RemoveAll(dst); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rootsFolder, dst); err != nil {
		t.Fatal(err)
	}
	d, err := openDataFolder(dst, "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	if err := d.restoreFrom(src); err == nil || !strings.Contains(err.Error(), "without leaving") {
		t.Errorf("restore into a link to %s: %v", rootsFolder, err)
	}
	copied := filepath.Join(t.TempDir(), "copy")
	if err := d.copyTo(copied); err == nil || !strings.Contains(err.Error(), "without leaving") {
		t.Errorf("backup from a link to %s: %v", rootsFolder, err)
	}
	if entries, _ := os.ReadDir(copied); len(entries) != 0 || len(*calls) != 0 {
		t.Errorf("%d entries copied, %d owners set, want none", len(entries), len(*calls))
	}
}

// The database is restored between the look at the folder and the copy, which
// can take minutes: time enough to replace the folder or one above it.
func TestDataFolder1410_AFolderReplacedAfterTheCheckIsNotFollowed(t *testing.T) {
	calls := asRoot1410(t)
	src, parent, dst := restoreFixture(t)
	d, err := openDataFolder(dst, "")
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	if err := os.Rename(parent, parent+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rootsFolder, parent); err != nil {
		t.Fatal(err)
	}
	if err := d.restoreFrom(src); err == nil || len(*calls) != 0 {
		t.Errorf("restore after the swap: %v, %d owners set", err, len(*calls))
	}
}

func TestDataFolder1410_TheConfigsOwnerDecidesOnlyOverTheirOwnFolders(t *testing.T) {
	asRoot1410(t)
	dir := t.TempDir()
	config := filepath.Join(dir, "vornik.yaml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.yaml") // a link of the user's to a file of root's
	if err := os.Symlink("/etc/passwd", link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{config, link} {
		for _, path := range []string{rootsFolder, rootsFolder + "/vornik-not-there"} {
			if d, err := openDataFolder(path, c); err == nil || !strings.Contains(err.Error(), "give the config file to root") {
				d.close()
				t.Errorf("%s may name %s: %v", c, path, err)
			}
		}
		d, err := openDataFolder(filepath.Join(dir, "artifacts"), c)
		if err != nil {
			t.Errorf("the user's own folder is refused: %v", err)
		}
		d.close()
	}
	for _, c := range []string{"", "/etc/passwd"} { // no config, and one of root's
		d, err := openDataFolder(rootsFolder, c)
		if err != nil {
			t.Errorf("root's config %q may not name root's folder: %v", c, err)
		}
		d.close()
	}
}

func TestRootsLastFolder1410(t *testing.T) {
	asRoot1410(t)
	dir := t.TempDir()
	base, _, owner, err := rootsLastFolder(dir)
	if err != nil || owner != os.Getuid() {
		t.Fatalf("base %s of uid %d (%v), want one of uid %d", base, owner, err, os.Getuid())
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string][2]string{
		dir:                          {base, strings.TrimPrefix(strings.TrimPrefix(resolved, base), "/")},
		"/":                          {"/", "."},
		rootsFolder:                  {"/", "usr/bin"},
		"/vornik-not-there/a/b":      {"/", "vornik-not-there/a/b"},
		"/proc/self/../../usr/bin/x": {"/", "usr/bin/x"},
	} {
		base, rel, _, err := rootsLastFolder(path)
		if rel == "." && want[1] == "" {
			rel = ""
		}
		if err != nil || base != want[0] || rel != want[1] {
			t.Errorf("%s: base %q, rest %q (%v), want %q", path, base, rel, err, want)
		}
	}
	if _, _, _, err := rootsLastFolder("/etc/passwd/x"); err == nil {
		t.Error("a file in the way is accepted")
	}
}

// As root, nothing from the env files beside the config may reach the programs
// that backup and restore start, or choose where the archive is unpacked.
func TestLoadConfig1410_TheEnvFilesDoNotStayInRootsEnvironment(t *testing.T) {
	for _, c := range []struct {
		euid int
		want string
	}{{0, ""}, {1000, "/planted"}} {
		withRestoreSeams(t, c.euid)
		dir := t.TempDir()
		config := filepath.Join(dir, "config.yaml")
		for path, text := range map[string]string{
			config:                           "api:\n  auth_enabled: false\ndatabase:\n  driver: sqlite\n  path: ${PLANTED_NAME}\n",
			filepath.Join(dir, "vornik.env"): "PLANTED_NAME=" + dir + "/a.db\nTMPDIR=/planted\nPSQLRC=/planted\n",
		} {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("VORNIK_CONFIG", config)
		t.Setenv("TMPDIR", "")
		t.Setenv("PSQLRC", "")
		t.Setenv("PLANTED_NAME", "")
		t.Setenv("KEPT", "a=b")
		cfg, _, err := loadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Database.Path != dir+"/a.db" {
			t.Errorf("uid %d: the config lost its value from the env file: %q", c.euid, cfg.Database.Path)
		}
		if a, b := os.Getenv("TMPDIR"), os.Getenv("PSQLRC"); a != c.want || b != c.want {
			t.Errorf("uid %d: TMPDIR=%q PSQLRC=%q, want %q", c.euid, a, b, c.want)
		}
		if os.Getenv("KEPT") != "a=b" {
			t.Errorf("uid %d: KEPT=%q", c.euid, os.Getenv("KEPT"))
		}
	}
}
