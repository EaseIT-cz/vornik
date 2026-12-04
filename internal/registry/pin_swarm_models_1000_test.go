package registry

import (
	"os"
	"strings"
	"testing"
)

// GitHub #1000 (public agent benchmark design §7.2 step 3, review 7e0c F1,
// F2): a comparison arm pins every role to its model, clears modelFallback
// (a weaker model would fire it more often, mixing a second model into the
// axis) and modelTier (tier resolution at load must not overwrite the pin).
func TestPinSwarmRoleModels1000(t *testing.T) {
	orig, err := os.ReadFile("../../configs/swarms/dev-swarm.md")
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := PinSwarmRoleModels(orig, "vllm/model-a")
	if err != nil {
		t.Fatal(err)
	}
	sw, err := ParseSwarmMarkdown(pinned, "dev-swarm.md")
	if err != nil {
		t.Fatalf("pinned file does not parse: %v", err)
	}
	if len(sw.Roles) == 0 {
		t.Fatal("no roles")
	}
	for _, r := range sw.Roles {
		if r.Model != "vllm/model-a" || r.ModelFallback != "" || r.ModelTier != "" {
			t.Errorf("role %s: model %q fallback %q tier %q", r.Name, r.Model, r.ModelFallback, r.ModelTier)
		}
	}
	// The body (the role prompts) is untouched, and so is everything after
	// the front matter's closing marker.
	_, origBody, _ := splitFrontmatter(orig, swarmKindLabel, "dev-swarm.md")
	_, pinBody, _ := splitFrontmatter(pinned, swarmKindLabel, "dev-swarm.md")
	if string(origBody) != string(pinBody) {
		t.Error("the swarm body changed")
	}
	if !strings.Contains(string(pinned), "forced ephemeral") {
		t.Error("front-matter comments were lost")
	}
	// Pinning again is a no-op: the same bytes.
	again, err := PinSwarmRoleModels(pinned, "vllm/model-a")
	if err != nil || string(again) != string(pinned) {
		t.Errorf("re-pin changed the file (%v)", err)
	}
}

func TestPinSwarmRoleModelsRefusesEmptyModel1000(t *testing.T) {
	orig, _ := os.ReadFile("../../configs/swarms/dev-swarm.md")
	if _, err := PinSwarmRoleModels(orig, " "); err == nil {
		t.Fatal("an empty model must be refused")
	}
}
