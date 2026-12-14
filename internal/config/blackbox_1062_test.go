package config

import "testing"

// GitHub #1062 C: the chronic_failure block's defaults and refusals.
func TestChronicFailureConfig_1062(t *testing.T) {
	r := ChronicFailureConfig{}.Resolved()
	if r.Enabled || r.Threshold != 0.30 || r.MinRuns != 20 {
		t.Fatalf("defaults %+v, want off, 0.30, 20", r)
	}
	if err := (BlackboxConfig{ChronicFailure: ChronicFailureConfig{Enabled: true, Threshold: 0.4, MinRuns: 50}}).validate(); err != nil {
		t.Fatalf("a valid block refused: %v", err)
	}
	if err := (BlackboxConfig{ChronicFailure: ChronicFailureConfig{Enabled: true}}).validate(); err != nil {
		t.Fatalf("zeros select the defaults and are accepted: %v", err)
	}
	for name, c := range map[string]ChronicFailureConfig{
		"threshold above 1":  {Threshold: 1.2},
		"negative threshold": {Threshold: -0.1},
		"negative min_runs":  {MinRuns: -1},
	} {
		if err := (BlackboxConfig{ChronicFailure: c}).validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
