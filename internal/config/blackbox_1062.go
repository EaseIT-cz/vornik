package config

import "fmt"

// ChronicFailureConfig tunes the opt-in chronic_failure trigger class
// (GitHub #1062 C; self-healing workflow genome design, amendment
// 2026-12-09 #1062 C), BlackboxConfig.ChronicFailure. Off by default: the
// detector runs its failure_rate_spike and cost_regression rules only.
type ChronicFailureConfig struct {
	Enabled   bool    `yaml:"enabled" doc:"Evaluate the chronic_failure trigger. Default false." since:"2026.12.3"`
	Threshold float64 `yaml:"threshold" doc:"Absolute execution failure rate, over the 7-day baseline plus the last 24 hours and over the last 24 hours alone, at or above which it fires (0 = 0.30)." since:"2026.12.3"`
	MinRuns   int     `yaml:"min_runs" doc:"Executions a workflow needs in the 7-day baseline plus the last 24 hours, 8 days in all (0 = 20)." since:"2026.12.3"`
}

// Resolved fills the defaults.
func (c ChronicFailureConfig) Resolved() ChronicFailureConfig {
	if c.Threshold == 0 {
		c.Threshold = 0.30
	}
	if c.MinRuns == 0 {
		c.MinRuns = 20
	}
	return c
}

func (b BlackboxConfig) validate() error {
	c := b.ChronicFailure
	if c.Threshold < 0 || c.Threshold > 1 {
		return fmt.Errorf("blackbox.chronic_failure.threshold must be 0 (the default 0.30) or in (0, 1], got %v", c.Threshold)
	}
	if c.MinRuns < 0 {
		return fmt.Errorf("blackbox.chronic_failure.min_runs must be 0 (the default 20) or positive, got %d", c.MinRuns)
	}
	return nil
}
