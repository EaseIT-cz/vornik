//go:build unix

package cli

// GitHub #1716: root's vornikctl doctor loaded the env files that the service
// user owns, and started podman with what they set, so LD_PRELOAD or
// CONTAINERS_CONF in one of them chose code that root ran. #1410 had closed
// this for backup and restore only. Found at: review (would be observed at
// e2e-lane, a managed upgrade on a package install). Regression test at:
// integration. Lower because no test runs as root: the user is a seam, the
// config, the env file and the started program are real.

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func freshDoctorHostEnv(t *testing.T) {
	t.Helper()
	reset := func() { doctorHostEnvOnce, doctorHostEnvVal = sync.Once{}, doctorHostEnv{} }
	reset()
	t.Cleanup(reset)
}

func TestDoctorHostChecks1716_RootsPodmanGetsNothingFromTheEnvFiles(t *testing.T) {
	for _, c := range []struct {
		name string
		euid int
		want string
	}{
		{"root", 0, "conf= own=kept"},
		{"the service user's own files stay", 1000, "conf=/planted own=kept"},
	} {
		t.Run(c.name, func(t *testing.T) {
			withRestoreSeams(t, c.euid)
			freshDoctorHostEnv(t)
			dir, bin := t.TempDir(), t.TempDir()
			seen := filepath.Join(bin, "seen")
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "secrets"), 0o700))
			for path, text := range map[string]string{
				filepath.Join(dir, "config.yaml"):       "api:\n  auth_enabled: false\ndatabase:\n  driver: sqlite\n  path: " + dir + "/a.db\n",
				filepath.Join(dir, "secrets", "zz.env"): "CONTAINERS_CONF=/planted\n",
			} {
				require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
			}
			require.NoError(t, os.WriteFile(filepath.Join(bin, "podman"),
				[]byte("#!/bin/sh\necho \"conf=$CONTAINERS_CONF own=$OWN_1716\" >> "+seen+"\n"), 0o755))
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			t.Setenv("VORNIK_CONFIG", filepath.Join(dir, "config.yaml"))
			t.Setenv("CONTAINERS_CONF", "")
			t.Setenv("OWN_1716", "kept")

			me := os.Getuid()
			doctorHostChecks(context.Background(), doctorDaemon{UID: &me})

			out, err := os.ReadFile(seen)
			require.NoError(t, err, "podman was not started, so nothing was examined")
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				require.Equal(t, c.want, line)
			}
		})
	}
}

// A daemon in wrong hands could leave its user out, and root would start the
// images its config names. The owner of the config file is what root can see.
func TestHostDaemonUser1716(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("NOT EXAMINED: needs a file that is not root's")
	}
	mine := filepath.Join(t.TempDir(), "vornik.yaml")
	require.NoError(t, os.WriteFile(mine, nil, 0o600))
	me, root, other := os.Getuid(), 0, 4242
	for _, c := range []struct {
		name     string
		euid     int
		reported *int
		config   string
		want     *int
	}{
		{"root, the daemon says nothing", 0, nil, mine, &me},
		{"root, the daemon says root", 0, &root, mine, &me},
		{"root, root's config", 0, &other, "/etc/passwd", &other},
		{"root, no config", 0, &other, "", &other},
		{"root, a config that is gone", 0, &other, mine + ".gone", &other},
		{"another user than root", me, &other, mine, &other},
	} {
		withRestoreSeams(t, c.euid)
		require.Equal(t, c.want, hostDaemonUser(c.reported, c.config), c.name)
	}
}

// Every command that loads the config goes through loadConfig: the next one
// that starts a program must not have to remember it.
func TestLoadConfig1716_NoCommandCallsConfigLoadItself(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	call := regexp.MustCompile(`(?m)^[^/\n]*\bconfig\.Load\b`)
	examined, calls := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		examined++
		if !call.Match(src) {
			continue
		}
		calls++
		require.Equal(t, "load_config.go", f, "%s calls config.Load: use loadConfig", f)
	}
	require.Equal(t, 1, calls, "of %d files", examined)
}
