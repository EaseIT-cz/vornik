package service

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestMirrorOneFile_RejectsAbsoluteRelPath(t *testing.T) {
	sourceRoot := t.TempDir()
	sourceConfigsDir := filepath.Join(sourceRoot, "configs")
	if target, staged, _, err := mirrorOneFile(sourceRoot, sourceConfigsDir, "/tmp/evil.yaml", []byte("x"), zerolog.Nop()); err == nil {
		t.Fatalf("absolute rel path must be refused, got target=%q staged=%v", target, staged)
	} else if !strings.Contains(err.Error(), "safe relative path") {
		t.Fatalf("absolute rel path error = %v, want safe-relative refusal", err)
	}
}

// GitHub #1548: the mirror truncated the source file before writing it, so a
// full disk left it empty. A reader that opened it before keeps the old one.
func TestMirrorOneFile_ReplacesTheSourceFileWhole(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "config.yaml")
	if err := os.WriteFile(path, []byte("old: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = before.Close() }()
	if _, staged, _, err := mirrorOneFile(root, root, "config.yaml", []byte("new: 1\n"), zerolog.Nop()); err != nil || !staged {
		t.Fatalf("staged %v, err %v", staged, err)
	}
	if got, _ := io.ReadAll(before); string(got) != "old: 1\n" {
		t.Errorf("the file was written in place: %q", got)
	}
}
