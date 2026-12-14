package config

// GitHub #809 (agent-benchmark design, Amendment 2026-11-18 (#809)): the
// learning study's bench-only switches. Every key under bench.learning is
// refused unless bench.instance is true and the daemon writes an agentbench_
// database (change 6), and a reload may not change the block.

import (
	"fmt"
	"strings"
)

// BenchConfig marks a benchmark daemon and carries the learning study's
// switches. Off and empty by default.
type BenchConfig struct {
	Instance bool                `yaml:"instance" doc:"This daemon is an isolated benchmark instance. Required, with an agentbench_ database, before any bench.learning key is accepted." since:"2026.11.7"`
	Learning BenchLearningConfig `yaml:"learning" doc:"The learning study's bench-only switches (GitHub #809). Refused on any daemon that is not a bench instance; not reloadable." since:"2026.11.7"`
}

// BenchLearningConfig is the bench-only learning block.
type BenchLearningConfig struct {
	Trigger BenchLearningTrigger `yaml:"trigger" doc:"The bench trigger: an absolute failure-rate trigger evaluated during the warm-up pass, for the blackbox arms." since:"2026.11.7"`
	// InstinctEvery drives the instinct worker every N completed warm-up
	// tasks instead of on the clock (GitHub #1062 E; amendment 2026-12-10
	// #1062 E). 0 keeps the wall-clock ticker.
	InstinctEvery int  `yaml:"instinct_every" doc:"Drive the instinct worker every N completed warm-up tasks through the bench route, instead of every instinct.cadence_seconds (0 = the clock)." since:"2026.12.3"`
	Auto          bool `yaml:"auto" doc:"Run the operator's generate, replay-trial and promote steps on each bench trigger, within the shipped scorecard gate." since:"2026.11.7"`
}

// BenchLearningTrigger tunes the bench trigger. The tuning values stay in the
// arm's config hash; only Enabled is the learning axis.
type BenchLearningTrigger struct {
	Enabled    bool    `yaml:"enabled" doc:"Evaluate the bench trigger." since:"2026.11.7"`
	Every      int     `yaml:"every" doc:"Evaluate after every N completed tasks (0 = 5)." since:"2026.11.7"`
	MinSamples int     `yaml:"min_samples" doc:"Runs a workflow needs before it is evaluated (0 = 5)." since:"2026.11.7"`
	Threshold  float64 `yaml:"threshold" doc:"Failure rate at or above which a trigger is written (0 = 0.3)." since:"2026.11.7"`
}

// Resolved fills the defaults.
func (t BenchLearningTrigger) Resolved() BenchLearningTrigger {
	if t.Every <= 0 {
		t.Every = 5
	}
	if t.MinSamples <= 0 {
		t.MinSamples = 5
	}
	if t.Threshold <= 0 {
		t.Threshold = 0.3
	}
	return t
}

// Set reports whether any bench.learning key is set.
func (l BenchLearningConfig) Set() bool { return l != BenchLearningConfig{} }

// validate refuses a bench.learning block on a daemon that is not a bench
// instance writing an agentbench_ database.
//
// Since #890 (design §12.37) it also refuses a driver other than Postgres:
// the freeze names its database by the Postgres OID.
func (b BenchConfig) validate(databaseName, driver string) error {
	if !b.Learning.Set() {
		return nil
	}
	if driver != "" && driver != "postgres" {
		return fmt.Errorf("bench.learning is set, but database.driver is %q: the learning study's freeze names its database by its Postgres OID, so a learning bench runs on postgres", driver)
	}
	if !b.Instance || !strings.HasPrefix(databaseName, "agentbench_") {
		return fmt.Errorf("bench.learning is set, but this daemon is not a benchmark instance "+
			"(it needs bench.instance: true and a database named agentbench_*, this one is %q): "+
			"the learning study's switches never run outside a bench", databaseName)
	}
	return nil
}

// validateInstinctEvery refuses a negative instinct_every and one set with
// instincts off: a driven worker with nothing to drive is a study that
// silently learns nothing (GitHub #1062 E).
func validateInstinctEvery(b BenchConfig, instinctEnabled bool) error {
	n := b.Learning.InstinctEvery
	if n < 0 {
		return fmt.Errorf("bench.learning.instinct_every must be 0 (the clock) or positive, got %d", n)
	}
	if n > 0 && !instinctEnabled {
		return fmt.Errorf("bench.learning.instinct_every is %d, but instinct.enabled is false: there is no worker to drive", n)
	}
	return nil
}
