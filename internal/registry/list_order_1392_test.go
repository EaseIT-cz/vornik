package registry

import (
	"fmt"
	"sort"
	"testing"
)

// GitHub #1392: /api/v1/swarms and /api/v1/workflows came back in another order
// on every call, because the lists were read from a map.
func TestLists1392_ComeInOrder(t *testing.T) {
	r := New()
	for i := range 20 {
		id := fmt.Sprintf("s%02d", i)
		r.swarms[id], r.workflows[id] = &Swarm{ID: id}, &Workflow{ID: id}
	}
	swarms, workflows := r.ListSwarms(), r.ListWorkflows()
	if len(swarms) != 20 || !sort.SliceIsSorted(swarms, func(i, j int) bool { return swarms[i].ID < swarms[j].ID }) {
		t.Error("swarms are not in order")
	}
	if len(workflows) != 20 || !sort.SliceIsSorted(workflows, func(i, j int) bool { return workflows[i].ID < workflows[j].ID }) {
		t.Error("workflows are not in order")
	}
}
