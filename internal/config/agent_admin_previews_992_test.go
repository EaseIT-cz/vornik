package config

import "testing"

// GitHub #992: what an install gets without a setting, and the ceiling on the
// money one preview may spend.
func TestPreviewLimits_992(t *testing.T) {
	var d AgentAdminConfig
	if !d.PreviewsOn() || d.EffectivePreviewUSD() != 0.50 || d.EffectivePreviewsPerDay() != 5 || PreviewDeadline.Minutes() != 10 {
		t.Fatalf("defaults: %v %v %v %v", d.PreviewsOn(), d.EffectivePreviewUSD(), d.EffectivePreviewsPerDay(), PreviewDeadline)
	}
	off := false
	set := AgentAdminConfig{PreviewsEnabled: &off, PreviewUSD: 5, PreviewsPerDay: 1}
	if set.PreviewsOn() || set.EffectivePreviewUSD() != 5 || set.EffectivePreviewsPerDay() != 1 {
		t.Fatalf("set: %+v", set)
	}
	for _, tc := range []struct {
		usd  float64
		day  int
		good bool
	}{{0, 0, true}, {5, 3, true}, {5.01, 0, false}, {-1, 0, false}, {0, -1, false}} {
		c := Config{AgentAdmin: AgentAdminConfig{PreviewUSD: tc.usd, PreviewsPerDay: tc.day}}
		if err := c.AgentAdmin.validatePreviews(); (err == nil) != tc.good {
			t.Errorf("preview_usd %v previews_per_day %d: %v", tc.usd, tc.day, err)
		}
	}
}
