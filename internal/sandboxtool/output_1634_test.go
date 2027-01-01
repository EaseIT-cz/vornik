package sandboxtool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// GitHub #1634 (security, process-spawn law §7.2 amendment 2026-12-29): the
// daemon opened a tool's result by its path. A parser that a crafted file has
// taken over could leave a link there, and the daemon followed it on the host.
func TestRun1634_RefusesAResultThatIsNotAFile(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, leave := range map[string]func(out string) error{
		"a link to a host file":   func(out string) error { return os.Symlink(secret, filepath.Join(out, "output.html")) },
		"a link to a host folder": func(out string) error { return os.Symlink(filepath.Dir(secret), filepath.Join(out, "frames")) },
		"a link that leads nowhere": func(out string) error {
			return os.Symlink("/nowhere", filepath.Join(out, "output.html"))
		},
		"a link inside a folder": func(out string) error {
			if err := os.Mkdir(filepath.Join(out, "frames"), 0o700); err != nil {
				return err
			}
			return os.Symlink(secret, filepath.Join(out, "frames", "1.png"))
		},
		"a pipe, which would block its reader": func(out string) error {
			return syscall.Mkfifo(filepath.Join(out, "output.html"), 0o600)
		},
		"a folder that cannot be read": func(out string) error { return os.Mkdir(filepath.Join(out, "frames"), 0) },
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakePodman{leave: leave}
			r := newRunner(t, f, nil)
			res, err := r.Run(context.Background(), renderSpec())
			if err == nil {
				res.Close()
				t.Fatal("the result was handed to the caller")
			}
			var re *RunError
			if !errors.As(err, &re) || re.Outcome != OutcomeFailed {
				t.Fatalf("err = %v, want a failed run", err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the message names the link's target: %v", err)
			}
			if left, _ := filepath.Glob(filepath.Join(r.cfg.ScratchRoot, "run-*")); len(left) != 0 {
				t.Errorf("the refused result was left on the disk: %v", left)
			}
			if b, err := os.ReadFile(secret); err != nil || string(b) != "host secret" {
				t.Errorf("the clean-up touched the link's target: %q, %v", b, err)
			}
		})
	}
}

func TestRun1634_TakesFilesAndFolders(t *testing.T) {
	f := &fakePodman{leave: func(out string) error {
		if err := os.Mkdir(filepath.Join(out, "frames"), 0o700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, "frames", "1.png"), []byte("x"), 0o600)
	}}
	res, err := newRunner(t, f, nil).Run(context.Background(), renderSpec())
	if err != nil {
		t.Fatal(err)
	}
	res.Close()
}
