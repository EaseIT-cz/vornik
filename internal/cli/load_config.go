package cli

import (
	"os"
	"strings"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/fileowner"
)

// loadConfig is config.Load for every vornikctl command; a test keeps the
// commands from calling config.Load themselves. Load also puts the env files
// beside the config into this process's environment. On a package install the
// service user owns those files, so as root they must not stay there: TMPDIR
// chooses where a backup is unpacked, and PSQLRC, LD_PRELOAD or CONTAINERS_CONF
// the code that a started psql or podman runs (GitHub #1410, #1716). The config
// has its values from them by then.
func loadConfig() (*config.Config, string, error) {
	before := os.Environ()
	cfg, path, err := config.Load()
	if restoreEUID() == 0 {
		os.Clearenv()
		for _, entry := range before {
			name, value, _ := strings.Cut(entry, "=")
			if err := os.Setenv(name, value); err != nil {
				return nil, "", err
			}
		}
	}
	return cfg, path, err
}

// hostDaemonUser is the user whose podman doctor would examine. As root, a
// config file that belongs to somebody else settles it: the daemon's own word
// does not, because a daemon in wrong hands could leave its user out and have
// root start the images its config names (GitHub #1716).
func hostDaemonUser(reported *int, configPath string) *int {
	if restoreEUID() != 0 || configPath == "" {
		return reported
	}
	fi, err := os.Stat(configPath)
	if err != nil {
		return reported
	}
	if owner, ok := fileowner.UID(fi); ok && owner != 0 {
		return &owner
	}
	return reported
}
