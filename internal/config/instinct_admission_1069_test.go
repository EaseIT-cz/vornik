package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// #1069: the admission keys parse under instinct and default off / 40.
func TestInstinctAdmission_ParsesAndDefaults_1069(t *testing.T) {
	var c InstinctConfig
	if err := yaml.Unmarshal([]byte("admission:\n  replay_verified: true\n  max_replays: 100\n"), &c); err != nil {
		t.Fatal(err)
	}
	if !c.Admission.ReplayVerified || c.Admission.EffectiveMaxReplays() != 100 {
		t.Fatalf("parsed %+v", c.Admission)
	}
	var off InstinctConfig
	if off.Admission.ReplayVerified || off.Admission.EffectiveMaxReplays() != DefaultMaxReplays {
		t.Fatalf("defaults %+v", off.Admission)
	}
}
