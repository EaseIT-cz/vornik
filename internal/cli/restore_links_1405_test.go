//go:build unix

package cli

// GitHub #1405: a restore wrote through a link that an agent had left in the
// workspaces, and as root it gave the files behind the link to the service
// user. Found at: review (an operator would observe it at e2e-lane:
// test/e2e/journeys TestBackupAndRestoreRefused restores over a link there).

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRestoreTree1405_WritesAndOwnsNothingBehindALink(t *testing.T) {
	calls := withRestoreSeams(t, 0)
	src, dst, host := t.TempDir(), t.TempDir(), t.TempDir()
	conf := filepath.Join(dst, "proj", "conf")
	for path, text := range map[string]string{
		filepath.Join(src, "proj", "conf", "job"): "archived",
		filepath.Join(host, "job"):                "the host's",
		filepath.Join(dst, "proj", "kept"):        "kept",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(host, conf); err != nil {
		t.Fatal(err)
	}
	hostInfo, err := os.Stat(host)
	if err != nil {
		t.Fatal(err)
	}
	record := restoreLchown
	restoreLchown = func(dir *os.Root, name string, uid, gid int) error {
		if info, err := dir.Stat("."); err != nil || os.SameFile(info, hostInfo) {
			t.Errorf("%s is given away in the host's folder (%v)", name, err)
		}
		return record(dir, name, uid, gid)
	}
	if err := restoreTree(src, dst); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{filepath.Join(host, "job"): "the host's", filepath.Join(conf, "job"): "archived"} {
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Errorf("%s holds %q (%v), want %q", path, b, err, want)
		}
	}
	if info, err := os.Lstat(conf); err != nil || !info.IsDir() {
		t.Errorf("conf is no folder: %v", err)
	}
	if n := len(*calls); n != 4 { // ".", proj, conf, job
		t.Errorf("%d owners set, want 4: %v", n, *calls)
	}
}

// The real call, which an ordinary user may make with their own ids.
func TestRestoreTree1405_TheOwnerCallWorksOnOpenFolders(t *testing.T) {
	oldE := restoreEUID
	restoreEUID = func() int { return 0 }
	defer func() { restoreEUID = oldE }()
	src, _, dst := restoreFixture(t)
	if err := restoreTree(src, dst); err != nil {
		t.Fatal(err)
	}
}
