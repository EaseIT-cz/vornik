package agentbench

import (
	"strings"
	"testing"
)

// GitHub #1000 (public agent benchmark design §7.5 item 3, review fa24 F-9):
// the pin is recorded in the journal, so a reader refuses a wrong-model
// batch whatever its file is called.

func TestMergeRefusesDifferentPins1000(t *testing.T) {
	a := chunkJournal("r-c0", 1, "t1")
	b := chunkJournal("r-c1", 2, "t1")
	a.Manifest.PinnedModel, b.Manifest.PinnedModel = "m-a", "m-b"
	if _, err := MergeJournals(a, b); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("batches pinned to different models must not merge, got %v", err)
	}
	b.Manifest.PinnedModel = "m-a"
	if _, err := MergeJournals(a, b); err != nil {
		t.Fatalf("same pin: %v", err)
	}
}

func TestCheckPinnedModel1000(t *testing.T) {
	j := chunkJournal("r", 1, "t1")
	if err := CheckPinnedModel(j); err != nil {
		t.Fatalf("an unpinned journal is not checked: %v", err)
	}
	j.Manifest.PinnedModel = "m-a"
	j.Manifest.Arm.Models = map[string]string{"lead": "m-a", "coder": "m-a"}
	if err := CheckPinnedModel(j); err != nil {
		t.Fatal(err)
	}
	j.Manifest.Arm.Models["coder"] = "m-b"
	if err := CheckPinnedModel(j); err == nil || !strings.Contains(err.Error(), "served m-b where the pin was m-a") {
		t.Fatalf("got %v", err)
	}
	j.Manifest.Arm.Models["coder"] = "m-a+m-b"
	if err := CheckPinnedModel(j); err == nil {
		t.Fatal("a role that served two models must be refused")
	}
}
