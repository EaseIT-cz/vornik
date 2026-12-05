package agentbench

import (
	"fmt"
	"testing"
)

// GitHub #1004 finding 13 (agent-quality benchmark design §12.48): a run
// merged from batches is sized by its own tasks, not its first batch's.
func journals1004(n int, pre PreRegistration, tiers map[string]TaskTier) []Journal {
	arm := ArmFields{HarnessVersion: HarnessVersion, Name: "a", TaskSetSHA256: "set"}
	first, _ := CheckPowerAt(pre.SigmaD, pre.SigmaN, pre.TargetDelta, 1, pre.Alpha)
	out := make([]Journal, n)
	for i := range out {
		id := fmt.Sprintf("t%02d", i)
		out[i] = Journal{Manifest: RunManifest{RunID: "r", Arm: arm, ArmKey: arm.Key(), PreRegistration: pre,
			Power: first, TaskTiers: tiers},
			TaskRuns: []TaskRun{{TaskID: id, Repeat: 1}}}
	}
	return out
}

func TestMergedRunIsSizedByItsTasks1004(t *testing.T) {
	pre := PreRegistration{Kind: RunKindComparison, SigmaD: 0.65, SigmaN: 40, TargetDelta: 0.288}
	merged, err := MergeJournals(journals1004(40, pre, nil)...)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := CheckPowerAt(0.65, 40, 0.288, 40, 0)
	if merged.Manifest.Power != want || merged.Manifest.Power.AvailablePairs != 40 {
		t.Fatalf("merged power %+v, want %+v", merged.Manifest.Power, want)
	}
	// One journal keeps its own block.
	one := journals1004(1, pre, nil)
	if got, _ := MergeJournals(one...); got.Manifest.Power != one[0].Manifest.Power {
		t.Fatal("a single journal's power block changed")
	}
	// A measurement pass is not sized.
	meas := PreRegistration{Kind: RunKindCalibration}
	if got, _ := MergeJournals(journals1004(5, meas, nil)...); got.Manifest.Power != (PowerCheck{}) {
		t.Fatalf("a measurement pass was sized: %+v", got.Manifest.Power)
	}
}

func TestMergedReleaseGateCountsGateTasks1004(t *testing.T) {
	pre := PreRegistration{Kind: RunKindComparison, SigmaD: 0.65, SigmaN: 40, TargetDelta: 0.288}
	pre.CalibrationSHA256, pre.NoiseFloorSHA256, pre.ReleaseGatePolicySHA256 = "c", "n", "p"
	tiers := map[string]TaskTier{}
	for i := 0; i < 10; i++ {
		tier := TaskTierExploratory
		if i < 4 {
			tier = TaskTierGate
		}
		tiers[fmt.Sprintf("t%02d", i)] = tier
	}
	merged, err := MergeJournals(journals1004(10, pre, tiers)...)
	if err != nil {
		t.Fatal(err)
	}
	if merged.Manifest.Power.AvailablePairs != 4 {
		t.Fatalf("release gate: %d available pairs, want the 4 gate tasks", merged.Manifest.Power.AvailablePairs)
	}
}
