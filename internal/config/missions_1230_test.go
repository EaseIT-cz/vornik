package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// GitHub #1230: missions are off unless the file turns them on, and the switch
// is read once at start, so a reload has to say that it waits for a restart.
func TestMissions1230_OffByDefault(t *testing.T) {
	for doc, want := range map[string]bool{"{}": false, "missions: {}": false, "missions: {enabled: true}": true} {
		var c Config
		if err := yaml.Unmarshal([]byte(doc), &c); err != nil {
			t.Fatal(err)
		}
		if c.Missions.Enabled != want {
			t.Errorf("%s: enabled = %v, want %v", doc, c.Missions.Enabled, want)
		}
	}
}

func TestMissions1230_ReloadNamesTheSwitchRestartOnly(t *testing.T) {
	was, now := minimalValidConfig(), minimalValidConfig()
	now.Missions.Enabled = true
	changed := DiffRestartOnly(RestartOnlySnapshotOf(was), RestartOnlySnapshotOf(now))
	if len(changed) != 1 || changed[0].Path != "missions.enabled" {
		t.Fatalf("restart-only changes = %+v, want missions.enabled", changed)
	}
}
