//go:build e2e_journeys

package journeys

import (
	"context"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/testutil/testenv"
	"vornik.io/vornik/test/e2e/testbed"
	"vornik.io/vornik/test/standins"
)

// The unhappy side of journey 4: a backup that cannot be made says so and
// leaves nothing that looks like one, and a restore that cannot work changes
// nothing.

// empty makes the machine's database empty again.
func (m *machine) empty(t *testing.T) {
	t.Helper()
	if _, err := m.db.Exec(`DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
}

// refused runs a vornikctl command that has to fail and say each of want.
func (m *machine) refused(t *testing.T, want []string, args ...string) {
	t.Helper()
	out, err := m.ctl(t, args...)
	if err == nil {
		t.Errorf("vornikctl %v succeeded:\n%s", args, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("vornikctl %v does not say %q:\n%s", args, w, out)
		}
	}
}

func (m *machine) state(t *testing.T) (map[string][]string, map[string]string) {
	t.Helper()
	all := map[string]string{}
	for _, dir := range []string{"artifacts", "workspaces", "secrets", "configs"} {
		for name, digest := range files(t, filepath.Join(m.Dir, dir)) {
			all[dir+"/"+name] = digest
		}
	}
	return m.tables(t), all
}

// unchanged fails when what does change the database or the folders.
func (m *machine) unchanged(t *testing.T, what func()) {
	t.Helper()
	rows, disk := m.state(t)
	what()
	nowRows, nowDisk := m.state(t)
	if a, b := fmt.Sprint(rows), fmt.Sprint(nowRows); a != b {
		t.Errorf("the database changed: %d tables, were %d", len(nowRows), len(rows))
	}
	if a, b := fmt.Sprint(disk), fmt.Sprint(nowDisk); a != b {
		t.Errorf("the files changed: %v, were %v", nowDisk, disk)
	}
}

// repack changes a copy of an archive.
func repack(t *testing.T, archive string, change func(dir string)) string {
	t.Helper()
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "changed.tgz")
	tar := func(args ...string) {
		t.Helper()
		cmd := exec.Command("tar", args...)
		cmd.Env = testenv.Clean()
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tar %v: %v %s", args, err, b)
		}
	}
	tar("-xzf", archive, "-C", dir)
	change(dir)
	tar("-czf", out, "-C", dir, ".")
	return out
}

// changeDump changes db.sql in an unpacked archive.
func changeDump(t *testing.T, dir string, change func(dump string) string) {
	t.Helper()
	p := filepath.Join(dir, "db.sql")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(change(string(b))), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBackupAndRestoreRefused(t *testing.T) {
	r := testbed.ThisTree(t, testbed.HasEnterprise())
	stock := standins.NewMCPServer("stock")
	stock.Token(savedToken, "shop")
	service := httptest.NewServer(stock)
	defer service.Close()

	server := testbed.Postgres(t)
	src := newMachine(t, r, server, savedOptions(server, nil, service.URL+"/mcp"))
	src.StartAgain(t)
	if testbed.HasEnterprise() {
		src.storeCredential(t, "STOCK_TOKEN", savedToken)
	}
	src.waitTask(t, testbed.Shop, src.CreateTask(t, testbed.Shop, savedReport+".", ""), "COMPLETED")
	src.Stop()
	good := filepath.Join(t.TempDir(), "good.tgz")
	src.mustCtl(t, "backup", "--restorable", "--out", good)

	other := testbed.Postgres(t)
	dst := newMachine(t, r, other, savedOptions(other, nil, service.URL+"/mcp"))

	t.Run("an archive cut in half", func(t *testing.T) {
		dst.empty(t)
		b, err := os.ReadFile(good)
		if err != nil {
			t.Fatal(err)
		}
		half := filepath.Join(t.TempDir(), "half.tgz")
		if err := os.WriteFile(half, b[:len(b)/2], 0o600); err != nil {
			t.Fatal(err)
		}
		dst.unchanged(t, func() { dst.refused(t, []string{"damaged or cut short"}, "restore", "--from", half, "--force") })
	})

	newer := repack(t, good, func(dir string) {
		p := filepath.Join(dir, "db.sql")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		head := regexp.MustCompile(`COPY public\.migrations \(version, name, applied_at\) FROM stdin;\n`).Find(b)
		if head == nil {
			t.Fatal("the dump has no list of migrations")
		}
		changed := strings.Replace(string(b), string(head), string(head)+"99999\tfrom a later release\t2026-12-25 12:00:00+00\n", 1)
		if err := os.WriteFile(p, []byte(changed), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("an archive of a newer version", func(t *testing.T) {
		dst.empty(t)
		dst.unchanged(t, func() { dst.refused(t, []string{"newer"}, "restore", "--from", newer, "--force") })
		src.unchanged(t, func() { src.refused(t, []string{"newer"}, "restore", "--from", newer, "--force", "--clean") })
	})

	t.Run("a dump with a command for psql", func(t *testing.T) {
		// #1410: psql runs shell commands that it finds in a file, as the user
		// who restores. pg_dump writes none, so such an archive was changed.
		ran := filepath.Join(t.TempDir(), "ran")
		for _, where := range []string{"start", "end"} {
			for _, command := range []string{`\! touch ` + ran, `SELECT 1 \g |touch ` + ran, "\\unrestrict x\n\\! touch " + ran} {
				planted := repack(t, good, func(dir string) {
					changeDump(t, dir, func(dump string) string {
						if where == "start" {
							return command + "\n" + dump
						}
						return dump + command + "\n"
					})
				})
				src.unchanged(t, func() {
					src.refused(t, []string{"the database is unchanged", "do not trust this archive"}, "restore", "--from", planted, "--force", "--clean")
				})
				if _, err := os.Stat(ran); err == nil {
					t.Fatalf("the restore ran %q from the %s of the dump", command, where)
				}
			}
		}
	})

	t.Run("an archive of before the restricted mode", func(t *testing.T) {
		// pg_dump has put \restrict into its dumps since August 2025. An archive
		// without it restores, and so does one that has it (every other case).
		older := repack(t, good, func(dir string) {
			changeDump(t, dir, func(dump string) string {
				lines := regexp.MustCompile(`(?m)^\\(un)?restrict .*\n`)
				if n := len(lines.FindAllString(dump, -1)); n != 2 {
					t.Errorf("this pg_dump writes %d restrict lines, want 2: the case of a newer archive is not examined", n)
				}
				return lines.ReplaceAllString(dump, "")
			})
		})
		dst.empty(t)
		dst.mustCtl(t, "restore", "--from", older, "--force")
	})

	t.Run("an installation that is not empty", func(t *testing.T) {
		src.unchanged(t, func() {
			src.refused(t, []string{"refusing restore", "--clean"}, "restore", "--from", good, "--force")
			src.refused(t, []string{"--force is required"}, "restore", "--from", good)
		})
	})

	t.Run("no folder for the secrets", func(t *testing.T) {
		dst.empty(t)
		secrets := filepath.Join(dst.Dir, "secrets")
		if err := os.Rename(secrets, secrets+".away"); err != nil {
			t.Fatal(err)
		}
		dst.unchanged(t, func() { dst.refused(t, []string{secrets}, "restore", "--from", good, "--force") })
		if err := os.Rename(secrets+".away", secrets); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a folder that cannot be written", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o500); err != nil { //nolint:gosec // a folder without the right to write
			t.Fatal(err)
		}
		src.refused(t, []string{"permission denied"}, "backup", "--out", filepath.Join(dir, "x.tgz"))
		if n := len(files(t, dir)); n != 0 {
			t.Errorf("%d files are there", n)
		}
	})

	t.Run("a full disk", func(t *testing.T) { fullDisk(t, src, good) })

	t.Run("a workspace with a socket", func(t *testing.T) {
		// git's file system monitor keeps one in .git
		dir := filepath.Join(src.Dir, "workspaces", testbed.Shop)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir) // a socket's path is at most 108 bytes
		l, err := net.Listen("unix", "monitor.ipc")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = l.Close() }()
		src.mustCtl(t, "backup", "--out", filepath.Join(t.TempDir(), "x.tgz"))
	})

	t.Run("a link that an agent left in a workspace", func(t *testing.T) {
		// #1405: the archive holds a folder where the workspace on the machine
		// has a link by now. The restore wrote into the link's target.
		job := filepath.Join("workspaces", testbed.Shop, "conf", "job")
		write := func(path, text string) {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(src.Dir, job), "archived")
		archive := filepath.Join(t.TempDir(), "x.tgz")
		src.mustCtl(t, "backup", "--restorable", "--out", archive)
		dst.empty(t)
		dst.mustCtl(t, "restore", "--from", archive, "--force")

		host := t.TempDir()
		write(filepath.Join(host, "job"), "the host's")
		conf := filepath.Dir(filepath.Join(dst.Dir, job))
		if err := os.RemoveAll(conf); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(host, conf); err != nil {
			t.Fatal(err)
		}
		dst.mustCtl(t, "restore", "--from", archive, "--force", "--clean")
		for path, want := range map[string]string{filepath.Join(host, "job"): "the host's", filepath.Join(dst.Dir, job): "archived"} {
			if b, err := os.ReadFile(path); err != nil || string(b) != want {
				t.Errorf("%s holds %q (%v), want %q", path, b, err, want)
			}
		}
		for _, m := range []*machine{src, dst} {
			if err := os.RemoveAll(filepath.Dir(filepath.Join(m.Dir, job))); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("a large workspace", func(t *testing.T) {
		// More files than an untrusted archive may hold, as one project with
		// its packages installed has.
		dir := filepath.Join(src.Dir, "workspaces", testbed.Shop, "packages")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		const many = 100_001
		for i := range many {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		large := filepath.Join(t.TempDir(), "large.tgz")
		src.mustCtl(t, "backup", "--restorable", "--out", large)
		dst.empty(t)
		dst.mustCtl(t, "restore", "--from", large, "--force")
		if n := len(files(t, filepath.Join(dst.Dir, "workspaces", testbed.Shop, "packages"))); n != many {
			t.Errorf("%d files are there, want %d", n, many)
		}
		for _, m := range []*machine{src, dst} {
			if err := os.RemoveAll(filepath.Join(m.Dir, "workspaces", testbed.Shop, "packages")); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("the secret key is missing", func(t *testing.T) { noKey(t, src, dst, good) })
}

// fullDisk makes backups onto a small disk of their own, on which an older
// backup of the same name lies.
func fullDisk(t *testing.T, m *machine, good string) {
	t.Helper()
	probe := exec.Command("unshare", "-Urm", "true")
	probe.Env = testenv.Clean()
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("NOT EXAMINED: this host lets no test mount a small disk: %v %s", err, out)
	}
	info, err := os.Stat(good)
	if err != nil {
		t.Fatal(err)
	}
	// The second size is a few blocks short: only the archive's end does not fit.
	for _, size := range []int64{info.Size() / 2, info.Size() - 8192} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		disk := t.TempDir()
		cmd := m.CtlCommand(ctx)
		script := `mount -t tmpfs -o size=` + fmt.Sprint(size/4096*4096) + ` tmpfs "$1" || exit 90
printf older > "$1/x.tgz"
"$2" backup --restorable --out "$1/x.tgz"; echo "exit $?"
echo "left: $(ls -A "$1"): $(head -c 100 "$1/x.tgz" | tr -d '\0')"`
		cmd.Args = []string{"unshare", "-Urm", "sh", "-c", script, "sh", disk, cmd.Path}
		if cmd.Path, err = exec.LookPath("unshare"); err != nil {
			t.Fatal(err)
		}
		b, err := cmd.CombinedOutput()
		out := string(b)
		if err != nil || !strings.Contains(out, "exit 1\n") || !strings.Contains(out, "no space left on device") || strings.Contains(out, "backup written") {
			t.Errorf("%d bytes for an archive of %d: %v\n%s", size, info.Size(), err, out)
		}
		if !strings.Contains(out, "left: x.tgz: older") {
			t.Errorf("the older backup is not all that is there:\n%s", out)
		}
	}
}

// noKey: a backup without --restorable has no key. The credential of the
// first machine then stays closed, the doctor says why, and the key opens it.
func noKey(t *testing.T, src, dst *machine, good string) {
	t.Helper()
	plain := filepath.Join(t.TempDir(), "plain.tgz")
	if out := src.mustCtl(t, "backup", "--out", plain); !strings.Contains(out, "--restorable") {
		t.Errorf("the backup does not say that the secrets are not in it:\n%s", out)
	}
	secrets := filepath.Join(src.Dir, "secrets")
	if err := os.Rename(secrets, secrets+".away"); err != nil {
		t.Fatal(err)
	}
	none := filepath.Join(t.TempDir(), "none.tgz")
	src.refused(t, []string{secrets}, "backup", "--restorable", "--out", none)
	if _, err := os.Stat(none); !os.IsNotExist(err) {
		t.Errorf("a backup without the secrets it promised is there: %v", err)
	}
	if err := os.Rename(secrets+".away", secrets); err != nil {
		t.Fatal(err)
	}

	dst.empty(t)
	_ = os.Remove(filepath.Join(dst.Dir, "secrets", "store.key"))
	dst.mustCtl(t, "restore", "--from", plain, "--force")
	dst.StartAgain(t)
	if !testbed.HasEnterprise() {
		return
	}
	out, _ := dst.ctl(t, "doctor", "--json")
	if !regexp.MustCompile(`"secret_store_key"[^{}]*"(ERROR|WARNING)"`).MatchString(strings.Join(strings.Fields(out), "")) {
		t.Errorf("the doctor does not name the missing key:\n%.3000s", out)
	}
	if _, err := os.Stat(filepath.Join(dst.Dir, "secrets", "store.key")); err == nil {
		t.Error("the daemon made a new key, which opens nothing")
	}
	dst.Stop()

	cmd := exec.Command("tar", "-xzf", good, "-C", dst.Dir, "secrets")
	cmd.Env = testenv.Clean()
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	dst.StartAgain(t)
	dst.doctor(t)
}

// TestBackupOfSQLite: vornikctl backs up PostgreSQL. On SQLite it says so,
// and reaches for no other database.
func TestBackupOfSQLite(t *testing.T) {
	// No server listens on port 1: a vornikctl that ignores the driver must not
	// find the PostgreSQL of this host.
	m := newMachine(t, testbed.ThisTree(t, false), nil, testbed.Options{Config: func(c string) string {
		return strings.Replace(c, "  driver: sqlite\n", "  driver: sqlite\n  host: 127.0.0.1\n  port: 1\n", 1)
	}})
	m.StartAgain(t)
	out := filepath.Join(t.TempDir(), "x.tgz")
	m.refused(t, []string{"SQLite", m.Database}, "backup", "--out", out)
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("an archive is there: %v", err)
	}
	m.refused(t, []string{"SQLite"}, "restore", "--from", out, "--force")
	if text, _ := m.ctl(t, "backup", "--out", out); strings.Contains(text, "not the test's database") {
		t.Errorf("vornikctl reached for a PostgreSQL server that the installation does not name:\n%s", text)
	}
}
