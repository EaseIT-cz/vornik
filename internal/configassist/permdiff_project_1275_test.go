package configassist

import (
	"strings"
	"testing"
)

// GitHub #1275: the project's list is enforced, and an empty one restricts
// nothing. Removing it must read as a gain and starting it as a loss, not the
// other way round.
func TestProjectPermissionDiffReadsAnEmptyListAsNoRestriction_1275(t *testing.T) {
	const path, none = "projects/p.yaml", "projectId: p\n"
	const list = "projectId: p\npermissions:\n  allowedTools: [grep]\n"
	const wider = "projectId: p\npermissions:\n  allowedTools: [grep, run_shell]\n"
	diff := func(before, after string) PermissionDiff {
		d := EffectivePermissionDiff([]Op{{Path: path, Content: after}}, map[string][]byte{path: []byte(before)})
		if len(d) != 1 {
			t.Fatalf("got %d diffs", len(d))
		}
		return d[0]
	}
	if d := diff(list, none); len(d.Gains) != 1 || len(d.Loses) != 0 {
		t.Errorf("removing the list: %+v", d)
	}
	if d := diff(none, list); len(d.Gains) != 0 || len(d.Loses) != 1 || !strings.Contains(d.Loses[0], "grep") {
		t.Errorf("starting a list: %+v", d)
	}
	if d := diff(list, wider); len(d.Gains) != 1 || d.Gains[0] != "run_shell" || len(d.Loses) != 0 {
		t.Errorf("widening the list: %+v", d)
	}
}
