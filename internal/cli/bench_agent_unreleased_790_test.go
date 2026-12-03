package cli

// GitHub #790, then #998 (public agent benchmark design §2.1, §2.2): every
// task set is published at cut, so a release-gate run no longer refuses a
// published set; the journal records that the set was published. The
// --published-task-set flag is accepted and does nothing.

import (
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

func TestReleaseTaskSetPublished998(t *testing.T) {
	root := t.TempDir()
	published := filepath.Join(root, "internal/agentbench/tasksets/dev-swarm-tasks-v1.json")
	unreleased := filepath.Join(root, "internal/agentbench/tasksets/unreleased/dev-swarm-tasks-2027.json")
	if !releaseTaskSetPublished(published, "") {
		t.Fatal("a published set is not recorded as published")
	}
	if releaseTaskSetPublished(unreleased, "") {
		t.Fatal("a set under unreleased/ is recorded as published")
	}
	if !releaseTaskSetPublished(unreleased, published) {
		t.Fatal("one published set among several is recorded")
	}
}

func TestValidateReleaseRunInputs790_StrayFlagIsRefused(t *testing.T) {
	old := benchAgentPublishedTaskSet
	t.Cleanup(func() { benchAgentPublishedTaskSet = old })
	benchAgentPublishedTaskSet = true
	err := validateReleaseRunInputs(agentbench.PreRegistration{}, agentbench.ArmFields{}, nil)
	if err == nil || !strings.Contains(err.Error(), "--published-task-set") {
		t.Fatalf("a non-release run took --published-task-set: %v", err)
	}
}
