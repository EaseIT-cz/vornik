package service

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1471: a daemon whose runtime.default_network gives every agent the
// host's network says so once at its start, and starts. GitHub #1755: so does
// one without the key, whose agents get the open internet. Found at: review,
// observed at production (the daemon's log).
func TestStart_WarnsOfADefaultHostNetwork_1471(t *testing.T) {
	for value, want := range map[string]int{"host": 1, "": 1, " ": 1, "egress": 0, "daemon-only": 0, "none": 0} {
		t.Run(value, func(t *testing.T) {
			var log bytes.Buffer
			cfg := &config.Config{}
			cfg.Runtime.DefaultNetwork = value
			cfg.Node.Profile = "ui" // a start without podman
			cfg.Storage = config.StorageConfig{Backend: "filesystem", ArtifactsPath: t.TempDir()}
			c := &Container{Config: cfg, Logger: zerolog.New(&log), repos: &storage.Repositories{}}
			if err := c.initScheduler(); err != nil {
				t.Fatalf("the daemon must still start: %v", err)
			}
			if got := strings.Count(log.String(), "runtime.default_network is "); got != want {
				t.Errorf("%d warnings, want %d: %s", got, want, log.String())
			}
		})
	}
}
