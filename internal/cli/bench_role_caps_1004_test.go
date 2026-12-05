package cli

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #1004 finding 14 (design §12.50): pin-swarm raises role caps, run
// records them from the pinned file only, and compare shows them.
const swarm1004 = "---\nkind: swarm\nroles:\n  - name: \"lead\"\n    model: a\n    maxTokens: 2048\n  - name: \"coder\"\n    model: b\n    maxTokens: 16384\n---\nbody\n"

func TestPinSwarmFloorAndRoleCaps1004(t *testing.T) {
	dir := t.TempDir()
	f, keep := filepath.Join(dir, "dev-swarm.md"), filepath.Join(dir, "dev-swarm.md.orig")
	if err := os.WriteFile(f, []byte(swarm1004), 0o644); err != nil {
		t.Fatal(err)
	}
	sha, err := pinSwarmFile(f, keep, "m-a", 8192)
	if err != nil {
		t.Fatal(err)
	}
	// Resuming with a different floor is refused (stateless pin-swarm).
	if _, err := pinSwarmFile(f, keep, "m-a", 4096); err == nil {
		t.Fatal("a resume with a different floor was accepted")
	}
	var arm agentbench.ArmFields
	if err := stampRoleCaps(&arm, 8192, f, sha); err != nil {
		t.Fatal(err)
	}
	if arm.RoleMaxTokensFloor != 8192 || arm.RoleMaxTokens["lead"] != 8192 || arm.RoleMaxTokens["coder"] != 16384 {
		t.Fatalf("recorded %+v", arm)
	}
	if l := roleCapsLine(arm); !strings.Contains(l, "at least 8192") || !strings.Contains(l, "lead 8192") {
		t.Fatalf("line %q", l)
	}
	// A file that is not the pinned one is refused, as is a missing pin.
	wrong := fmt.Sprintf("%x", sha256.Sum256([]byte("other")))
	if err := stampRoleCaps(&agentbench.ArmFields{}, 8192, f, wrong); err == nil {
		t.Fatal("a file that is not the pin was read")
	}
	if err := stampRoleCaps(&agentbench.ArmFields{}, 8192, f, ""); err == nil {
		t.Fatal("--role-max-tokens without a pin was accepted")
	}
	if err := stampRoleCaps(&arm, 0, "", ""); err != nil {
		t.Fatal("no floor must be a no-op")
	}
	if !strings.Contains(roleCapsLine(agentbench.ArmFields{}), "not raised") {
		t.Fatal("an arm without a floor must say so")
	}
}
