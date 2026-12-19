package config

// InstinctAdmissionConfig gates replay-verified lessons (design
// 2026-12-10-replay-verified-lessons, #1069): a distilled recovery lesson is
// shown to agents only after replays of its source failure prove it. Off by
// default: nothing replays and retry exploration shows lessons as before.
type InstinctAdmissionConfig struct {
	ReplayVerified bool `yaml:"replay_verified" doc:"Show only lessons that replays of their source failure proved (default off)."`
	MaxReplays     int  `yaml:"max_replays" doc:"Most replay tasks one judging pass starts (0 = 40)."`
}

// DefaultMaxReplays is the judging pass bound when max_replays is 0.
const DefaultMaxReplays = 40

// EffectiveMaxReplays resolves the judging pass bound.
func (c InstinctAdmissionConfig) EffectiveMaxReplays() int {
	if c.MaxReplays <= 0 {
		return DefaultMaxReplays
	}
	return c.MaxReplays
}
