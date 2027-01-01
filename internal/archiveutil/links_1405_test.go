//go:build unix

package archiveutil

// GitHub #1405: a backup copied a host file that an agent put a link to in the
// place of a workspace file, and a restore wrote through a link left in the
// workspaces. Found at: review (an operator would observe both at e2e-lane:
// test/e2e/journeys TestBackupAndRestoreRefused restores over a link there).
// The swaps here need an exact moment, which the seam gives.

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const hostText = "HOST-SECRET"

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func text(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// swap runs do once, between CopyDir's look at path and its opening.
func swap(t *testing.T, path string, do func()) {
	t.Helper()
	done := false
	beforeCopy = func(p string) {
		if p == path && !done {
			done = true
			do()
		}
	}
	t.Cleanup(func() {
		beforeCopy = func(string) {}
		if !done {
			t.Errorf("the copy never came to %s", path)
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCopyDir1405_ASwappedSourceIsNotFollowed(t *testing.T) {
	for name, target := range map[string]func(src, host string) string{
		"to the host":             func(_, host string) string { return host },
		"to another project":      func(string, string) string { return "../other" },
		"to a folder beside it":   func(string, string) string { return "beside" },
		"by the host's full path": func(src, _ string) string { return filepath.Join(src, "other") },
	} {
		t.Run("a folder "+name, func(t *testing.T) {
			src, dst, host := t.TempDir(), t.TempDir(), t.TempDir()
			for _, dir := range []string{host, filepath.Join(src, "other"), filepath.Join(src, "proj", "beside")} {
				put(t, filepath.Join(dir, "job"), hostText)
			}
			conf := filepath.Join(src, "proj", "conf")
			put(t, filepath.Join(conf, "job"), "own")
			swap(t, conf, func() {
				must(t, os.RemoveAll(conf))
				must(t, os.Symlink(target(src, host), conf))
			})
			must(t, CopyDir(src, dst, nil))
			if got := text(t, filepath.Join(dst, "proj", "conf", "job")); got != "" {
				t.Errorf("the copy holds %q", got)
			}
		})
	}
	t.Run("the folder above a file", func(t *testing.T) {
		src, dst, host := t.TempDir(), t.TempDir(), t.TempDir()
		put(t, filepath.Join(host, "job"), hostText)
		conf := filepath.Join(src, "conf")
		put(t, filepath.Join(conf, "job"), "own")
		swap(t, filepath.Join(conf, "job"), func() {
			must(t, os.Rename(conf, conf+".away"))
			must(t, os.Symlink(host, conf))
		})
		must(t, CopyDir(src, dst, nil))
		if got := text(t, filepath.Join(dst, "conf", "job")); got != "own" {
			t.Errorf("the copy holds %q, want the workspace's own file", got)
		}
	})
	t.Run("a file", func(t *testing.T) {
		src, dst, host := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "store.key")
		put(t, host, hostText)
		note := filepath.Join(src, "note.txt")
		put(t, note, "own")
		swap(t, note, func() {
			must(t, os.Remove(note))
			must(t, os.Symlink(host, note))
		})
		must(t, CopyDir(src, dst, nil))
		if got := text(t, filepath.Join(dst, "note.txt")); got != "" {
			t.Errorf("the copy holds %q", got)
		}
	})
}

// A pipe in the file's place must not hold the backup.
func TestCopyDir1405_ASwappedPipeDoesNotHold(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	note := filepath.Join(src, "note.txt")
	put(t, note, "own")
	swap(t, note, func() {
		must(t, os.Remove(note))
		must(t, syscall.Mkfifo(note, 0o600))
	})
	done := make(chan error, 1)
	go func() { done <- CopyDir(src, dst, nil) }()
	select {
	case err := <-done:
		must(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("the pipe holds the copy")
	}
}

// A program that saves by renaming a new file over the old one is not an
// attack: the backup holds the new file.
func TestCopyDir1405_AFileSavedMeanwhileIsCopied(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	note := filepath.Join(src, "note.txt")
	put(t, note, "old")
	swap(t, note, func() {
		fresh := filepath.Join(t.TempDir(), "fresh")
		put(t, fresh, "new")
		must(t, os.Rename(fresh, note))
	})
	must(t, CopyDir(src, dst, nil))
	if got := text(t, filepath.Join(dst, "note.txt")); got != "new" {
		t.Errorf("the copy holds %q, want the new file", got)
	}
}

// No seam: a loop swaps the name while CopyDir runs. Before the fix this hit
// within a few copies.
func TestCopyDir1405_ALoopOfSwaps(t *testing.T) {
	src, host := t.TempDir(), filepath.Join(t.TempDir(), "store.key")
	put(t, host, hostText)
	note := filepath.Join(src, "note.txt")
	put(t, note, "own")
	var stop atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			_ = os.Symlink(host, filepath.Join(src, "l"))
			_ = os.Rename(filepath.Join(src, "l"), note)
			_ = os.WriteFile(filepath.Join(src, "r"), []byte("own"), 0o600)
			_ = os.Rename(filepath.Join(src, "r"), note)
		}
	}()
	defer func() { stop.Store(true); <-done }()
	parent := t.TempDir()
	for i := range 300 {
		dst := filepath.Join(parent, "copy")
		must(t, CopyDir(src, dst, nil))
		for _, name := range []string{"note.txt", "l", "r"} {
			if text(t, filepath.Join(dst, name)) == hostText {
				t.Fatalf("the host's file is in copy %d", i+1)
			}
		}
		must(t, os.RemoveAll(dst))
	}
}

func TestCopyDir1405_ALinkInTheDestinationIsReplaced(t *testing.T) {
	for name, target := range map[string]func(host string) string{
		"to the host":        func(host string) string { return host },
		"to another project": func(string) string { return "../other" },
		"to nothing":         func(string) string { return "absent" },
	} {
		t.Run(name, func(t *testing.T) {
			src, dst, host := t.TempDir(), t.TempDir(), t.TempDir()
			put(t, filepath.Join(src, "proj", "conf", "job"), "archived")
			put(t, filepath.Join(src, "proj", "note"), "archived")
			put(t, filepath.Join(host, "job"), hostText)
			put(t, filepath.Join(dst, "other", "job"), hostText)
			put(t, filepath.Join(dst, "proj", "kept"), "kept")
			must(t, os.Symlink(target(host), filepath.Join(dst, "proj", "conf")))
			must(t, os.Symlink(filepath.Join(host, "job"), filepath.Join(dst, "proj", "note")))
			must(t, os.Symlink("kept", filepath.Join(dst, "proj", "own-link")))
			must(t, CopyDir(src, dst, nil))
			for path, want := range map[string]string{
				filepath.Join(host, "job"):             hostText,
				filepath.Join(dst, "other", "job"):     hostText,
				filepath.Join(dst, "proj", "conf/job"): "archived",
				filepath.Join(dst, "proj", "note"):     "archived",
				filepath.Join(dst, "proj", "kept"):     "kept",
				filepath.Join(dst, "proj", "own-link"): "kept",
			} {
				if got := text(t, path); got != want {
					t.Errorf("%s holds %q, want %q", path, got, want)
				}
			}
		})
	}
}

// The operator may keep the folders themselves elsewhere. A source that was a
// link gave an empty backup without a word.
func TestCopyDir1405_TheFoldersThemselvesMayBeLinks(t *testing.T) {
	src, dst, links := t.TempDir(), t.TempDir(), t.TempDir()
	put(t, filepath.Join(src, "a", "note"), "own")
	must(t, os.Symlink(src, filepath.Join(links, "src")))
	must(t, os.Symlink(dst, filepath.Join(links, "dst")))
	must(t, CopyDir(filepath.Join(links, "src"), filepath.Join(links, "dst"), nil))
	if got := text(t, filepath.Join(dst, "a", "note")); got != "own" {
		t.Errorf("the copy holds %q", got)
	}
}

// git's objects are read-only, and a second restore replaces them.
func TestCopyDir1405_ReadOnlyFilesAreReplaced(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	object := filepath.Join(src, ".git", "objects", "ab")
	put(t, object, "object")
	must(t, os.Chmod(object, 0o400))
	for range 2 {
		must(t, CopyDir(src, dst, nil))
	}
	info, err := os.Lstat(filepath.Join(dst, ".git", "objects", "ab"))
	must(t, err)
	if info.Mode().Perm() != 0o400 || text(t, filepath.Join(dst, ".git", "objects", "ab")) != "object" {
		t.Errorf("mode %v", info.Mode())
	}
}
