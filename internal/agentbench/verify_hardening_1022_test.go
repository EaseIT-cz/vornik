package agentbench

import (
	"context"
	"encoding/hex"
	"testing"
)

// GitHub #1022 (the 2026.12.2 whole-change audit, review c60c): a draw's
// sample follows from its seed, a re-grade target stays in its tree, and a
// submission's model is one its journals recorded.

func TestCheckDraw1022(t *testing.T) {
	var seed [32]byte
	for i := range seed {
		seed[i] = byte(i)
	}
	ids := ids1002(40)
	good := ReproductionDraw{Seed: hex.EncodeToString(seed[:]), TaskIDs: ids, Sample: DrawSample(ids, seed)}
	if err := CheckDraw(good); err != nil {
		t.Fatalf("a fresh draw: %v", err)
	}
	edited := good
	edited.Sample = append([]string{ids[0]}, good.Sample[1:]...)
	if edited.Sample[0] == good.Sample[0] {
		edited.Sample[0] = ids[len(ids)-1]
	}
	for name, d := range map[string]ReproductionDraw{
		"edited sample": edited,
		"short seed":    {Seed: "abcd", TaskIDs: ids, Sample: good.Sample},
		"no task ids":   {Seed: good.Seed, Sample: good.Sample},
	} {
		if err := CheckDraw(d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRegradeTargetStaysInItsTree1022(t *testing.T) {
	for _, target := range []string{"../x", "/x"} {
		f := newFixture1001(t)
		f.in.Tasks[0].Targets = []string{target}
		refusedFor(t, VerifySubmission(context.Background(), f.in), "outside the re-grade tree")
	}
}

func TestSubmittedModelMustBeRecorded1022(t *testing.T) {
	f := newFixture1001(t)
	f.in.Journals[0].Manifest.Arm.Models = map[string]string{"coder": "other-model"}
	refusedFor(t, VerifySubmission(context.Background(), f.in), "names model")

	f = newFixture1001(t)
	f.in.Journals[0].Manifest.Arm.Models = map[string]string{"coder": "m", "lead": "m"}
	if rep := VerifySubmission(context.Background(), f.in); rep.Verdict != VerdictChecked {
		t.Fatalf("a recorded model: %+v", rep)
	}
}
