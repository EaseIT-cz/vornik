package config

import (
	"strings"
	"testing"
)

// GitHub #1062 E (agent-quality benchmark design, amendment 2026-12-10
// #1062 E): bench.learning.instinct_every is a bench-only switch; it needs
// instincts on and refuses a negative value.
func TestBenchInstinctEvery_1062(t *testing.T) {
	on := BenchConfig{Instance: true, Learning: BenchLearningConfig{InstinctEvery: 5}}
	if err := on.validate("agentbench_x", "postgres"); err != nil {
		t.Fatalf("a bench daemon: %v", err)
	}
	if err := on.validate("vornik", "postgres"); err == nil || !strings.Contains(err.Error(), "bench.learning") {
		t.Fatalf("off a bench: %v, want the bench.learning refusal", err)
	}
	if err := validateInstinctEvery(on, false); err == nil || !strings.Contains(err.Error(), "instinct.enabled") {
		t.Fatalf("instincts off: %v, want a refusal naming instinct.enabled", err)
	}
	if err := validateInstinctEvery(on, true); err != nil {
		t.Fatalf("instincts on: %v", err)
	}
	neg := BenchConfig{Instance: true, Learning: BenchLearningConfig{InstinctEvery: -1}}
	if err := validateInstinctEvery(neg, true); err == nil {
		t.Fatal("a negative instinct_every was accepted")
	}
	if err := validateInstinctEvery(BenchConfig{}, false); err != nil {
		t.Fatalf("unset with instincts off: %v", err)
	}
}
