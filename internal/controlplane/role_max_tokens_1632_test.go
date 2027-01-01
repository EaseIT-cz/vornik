package controlplane

// GitHub #1632: the repair chat proposes a role's maxTokens. Found at
// production, where the renderer also refused a swarm file over 64 KiB.

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

func TestRenderRoleMaxTokens1632(t *testing.T) {
	file := "---\nswarmId: s\nroles:\n  - name: reviewer # reads\n    maxTokens: 4096\n  - name: writer\n---\n" + strings.Repeat("Prose of the file.\n", 5000)
	if len(file) <= persistence.ProposalMaxFieldBytes {
		t.Fatal("the file must be larger than the review text's limit")
	}
	a := &Actionizer{ReadFile: func(string) ([]byte, error) { return []byte(file), nil }}
	for role, want := range map[string]string{"reviewer": "roles[reviewer].maxTokens: 4096 → 65536", "writer": "roles[writer].maxTokens: not set → 65536"} {
		rc, err := a.RenderRoleMaxTokens("s", role, 65536)
		if err != nil {
			t.Fatal(err)
		}
		if rc.Summary != want || rc.BaseHash == "" || !strings.Contains(rc.ApplyContent, "# reads") {
			t.Errorf("%s: %q, base hash %q", role, rc.Summary, rc.BaseHash)
		}
		evidence, err := json.Marshal(map[string]any{"change": rc.Change})
		if err != nil {
			t.Fatal(err)
		}
		if err := a.RevalidateChange("", string(evidence)); err != nil {
			t.Errorf("apply would refuse it: %v", err)
		}
		gone := strings.Replace(string(evidence), role, "nobody", 1)
		if err := a.RevalidateChange("", gone); err == nil {
			t.Error("a change of a role that is gone passed")
		}
	}
	if _, err := a.RenderRoleMaxTokens("s", "reviewer", 4096); !errors.Is(err, ErrChangeNotUseful) {
		t.Errorf("same value: %v", err)
	}
	for _, n := range []int{0, -1, MaxRoleMaxTokens + 1} {
		if _, err := a.RenderRoleMaxTokens("s", "reviewer", n); err == nil {
			t.Errorf("maxTokens %d was accepted", n)
		}
	}
	if _, err := a.RenderRoleMaxTokens("s", "nobody", 10); err == nil {
		t.Error("a role that does not exist was accepted")
	}
}
