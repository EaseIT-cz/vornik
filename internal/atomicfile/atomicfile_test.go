package atomicfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	file, link := filepath.Join(dir, "real.yaml"), filepath.Join(dir, "link.yaml")
	if err := os.WriteFile(file, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	// A reader that opened the file before the write keeps the whole old
	// content: the file is replaced, not truncated.
	open, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Close() }()
	if err := Write(link, []byte("new")); err != nil {
		t.Fatal(err)
	}
	old := make([]byte, 8)
	if n, _ := open.Read(old); string(old[:n]) != "old" {
		t.Errorf("the open file reads %q", old[:n])
	}
	if b, _ := os.ReadFile(file); string(b) != "new" {
		t.Errorf("content %q", b)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Error("the link was replaced by a file")
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	fresh := filepath.Join(dir, "fresh")
	if err := Write(fresh, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(fresh); fi.Mode().Perm() != 0o600 {
		t.Errorf("a new file's mode %v", fi.Mode().Perm())
	}
	if err := Write(filepath.Join(dir, "missing", "f"), nil); err == nil {
		t.Error("a missing directory must be an error")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 3 {
		t.Errorf("a temporary file was left: %v", entries)
	}
}
