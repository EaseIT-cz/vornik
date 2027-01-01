package registry

import (
	"strings"
	"testing"
)

// GitHub #1166: autonomy.preCheckAlertAfter defaults to 2 consecutive ticks.
func TestResolvePreCheckAlertAfter(t *testing.T) {
	for set, want := range map[int]int{0: 2, 1: 1, 5: 5} {
		p := &Project{}
		p.Autonomy.PreCheckAlertAfter = set
		if got := p.ResolvePreCheckAlertAfter(); got != want {
			t.Errorf("preCheckAlertAfter %d resolves to %d, want %d", set, got, want)
		}
	}
	var none *Project
	if got := none.ResolvePreCheckAlertAfter(); got != 2 {
		t.Errorf("nil project resolves to %d, want 2", got)
	}
}

// Out-of-range values are refused at load, so a negative number cannot read
// as "never alert".
func TestPreCheckAlertAfter_OutOfRangeIsRefused(t *testing.T) {
	for v, ok := range map[int]bool{-1: false, 0: true, 100: true, 101: false} {
		p := &Project{ID: "p1", SwarmID: "s", DefaultWorkflowID: "w"}
		p.Autonomy.PreCheckAlertAfter = v
		err := p.Validate("p1.yaml")
		refused := err != nil && strings.Contains(err.Error(), "autonomy.preCheckAlertAfter")
		if refused == ok {
			t.Errorf("preCheckAlertAfter %d: refused=%v (%v), want refused=%v", v, refused, err, !ok)
		}
	}
}
