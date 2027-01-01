package cli

import (
	"testing"

	"vornik.io/vornik/internal/config"
)

// The calibration embeds as the daemon does: without the setting a wide model
// would answer full-width vectors here only (GitHub #1191).
func TestBuildCalibrationEmbedConfig1191_CarriesShortening(t *testing.T) {
	for _, on := range []bool{true, false} {
		cfg := &config.Config{}
		cfg.Memory.EmbeddingShorten = on
		if got := buildCalibrationEmbedConfig(cfg).EmbeddingShorten; got != on {
			t.Errorf("setting %v: the embedder got %v", on, got)
		}
	}
}
