package registry

import "slices"

// NextAgentSteps are the steps that can be the first after current to run a
// model, when current succeeds, and whether the workflow can also end before
// one does. Only such a step reads a task's hint (GitHub #1818). The names are
// sorted; a step that is not in the workflow has none and ends.
func (w *Workflow) NextAgentSteps(current string) (steps []string, mayEnd bool) {
	seen := map[string]bool{}
	var walk func(id string)
	after := func(st WorkflowStep) {
		next := successEdges(st)
		if st.Type == "parallel" && st.Join != "" {
			next = []string{st.Join}
		}
		if len(next) == 0 {
			mayEnd = true
		}
		for _, n := range next {
			walk(n)
		}
	}
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		st, ok := w.Steps[id]
		switch {
		case !ok:
			mayEnd = true
		case st.Type == "agent" || st.Type == "plan" || st.Type == "decide":
			steps = append(steps, id)
		default:
			after(st)
		}
	}
	st, ok := w.Steps[current]
	if !ok {
		return nil, true
	}
	after(st)
	slices.Sort(steps)
	return steps, mayEnd
}
