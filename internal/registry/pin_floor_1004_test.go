package registry

import (
	"strings"
	"testing"
)

// GitHub #1004 finding 14 (agent-quality benchmark design §12.50): pin-swarm
// can raise every role's reply cap to a floor in the same edit as the model.
const swarm1004 = `---
kind: swarm
roles:
  - name: "lead"
    model: a
    maxTokens: 2048
  - name: "coder"
    model: a
    maxTokens: 16384
  - name: "tester"
    model: a
---
body
`

func TestPinSwarmRolesFloor1004(t *testing.T) {
	out, err := PinSwarmRoles([]byte(swarm1004), "m", 8192)
	if err != nil {
		t.Fatal(err)
	}
	caps, err := SwarmRoleMaxTokens(out)
	if err != nil {
		t.Fatal(err)
	}
	if caps["lead"] != 8192 || caps["coder"] != 16384 {
		t.Fatalf("caps %v: lead raised to the floor, coder kept above it", caps)
	}
	if _, set := caps["tester"]; set {
		t.Fatalf("a role with no cap of its own got one: %v", caps)
	}
	if !strings.Contains(string(out), "body") {
		t.Fatal("the body was lost")
	}
	// No floor is the model pin alone, byte for byte.
	plain, _ := PinSwarmRoleModels([]byte(swarm1004), "m")
	zero, _ := PinSwarmRoles([]byte(swarm1004), "m", 0)
	if string(plain) != string(zero) {
		t.Fatal("a zero floor changed the pin")
	}
	// The same inputs give the same bytes (the pinned hash is stable).
	again, _ := PinSwarmRoles([]byte(swarm1004), "m", 8192)
	if string(again) != string(out) {
		t.Fatal("the floored pin is not deterministic")
	}
}
