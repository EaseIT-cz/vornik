package config

import "testing"

// GitHub #1288: the daemon does not start in mode judge without a model.
func TestTaintLineageMode1288_JudgeNeedsAModel(t *testing.T) {
	if _, err := (TaintLineageConfig{EnforcementMode: "judge"}).TaintLineageMode(); err == nil {
		t.Fatal("judge without a model was accepted")
	}
	if mode, err := (TaintLineageConfig{EnforcementMode: "Judge", JudgeModel: "m"}).TaintLineageMode(); err != nil || mode != "judge" {
		t.Fatalf("%q, %v", mode, err)
	}
}
