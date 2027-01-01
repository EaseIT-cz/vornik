package config

import (
	"strings"
	"testing"
)

// GitHub #1318: unset keeps today's 20 candidates per arm; below 20 would shrink
// today's results and above 200 would read past what the index scan allows for.
func TestMemorySearchCandidatesPerArm_1318(t *testing.T) {
	if got := DefaultConfig().Memory.SearchCandidatesPerArm; got != 0 {
		t.Fatalf("default %d, want 0", got)
	}
	for n, ok := range map[int]bool{0: true, 20: true, 200: true, -1: false, 19: false, 201: false} {
		c := DefaultConfig()
		c.API.AuthEnabled = false
		c.Memory.SearchCandidatesPerArm = n
		err := c.Validate()
		if named := err != nil && strings.Contains(err.Error(), "memory.search_candidates_per_arm"); named == ok {
			t.Errorf("%d: accepted = %v, want %v (%v)", n, !named, ok, err)
		}
	}
}

// Today's rule for the hint before a delegation is the default.
func TestRecallHintWithoutReranker_OffByDefault_1318(t *testing.T) {
	if DefaultConfig().Memory.RecallHintWithoutReranker {
		t.Error("memory.recall_hint_without_reranker must be off by default")
	}
}

// A reload that changes either setting must say that a restart is needed.
func TestRestartOnly1318(t *testing.T) {
	for path, set := range map[string]func(*Config){
		"memory.search_candidates_per_arm":    func(c *Config) { c.Memory.SearchCandidatesPerArm = 50 },
		"memory.recall_hint_without_reranker": func(c *Config) { c.Memory.RecallHintWithoutReranker = true },
	} {
		now := &Config{}
		set(now)
		got := DiffRestartOnly(RestartOnlySnapshotOf(&Config{}), RestartOnlySnapshotOf(now))
		if len(got) != 1 || got[0].Path != path {
			t.Errorf("changes = %+v, want %s", got, path)
		}
	}
}
