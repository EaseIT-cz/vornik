package api

import (
	"fmt"
	"sort"
	"strings"

	"vornik.io/vornik/internal/modelfamily"
	"vornik.io/vornik/internal/registry"
)

// SetLiveRegistry wires the daemon's own registry, whose roles have their
// model tiers resolved, and the model of a role that names none.
func (h *DoctorHandlers) SetLiveRegistry(reg *registry.Registry, setupModel func() string) {
	if h != nil {
		h.liveRegistry, h.setupModel = reg, setupModel
	}
}

// checkIndependentCheckers compares the models of a step that checks with
// those of the steps it checks (GitHub #1306; 2026-12-23-missions-design.md 10.19).
func (h *DoctorHandlers) checkIndependentCheckers() DoctorCheck {
	const name = "independent_checkers"
	if h == nil || h.liveRegistry == nil || h.setupModel == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "the registry is not wired"}
	}
	items, pairs := sameFamilyCheckers(h.liveRegistry, h.setupModel())
	switch {
	case pairs == 0:
		// doctor-vacuous: every loaded project was examined and none has such a pair.
		return DoctorCheck{Name: name, Status: "OK", Message: "nothing to compare: no loaded workflow whose checking and checked roles are in a project's swarm uses independent_of"}
	case len(items) > 0:
		return DoctorCheck{Name: name, Status: "WARNING", Items: items,
			Message: fmt.Sprintf("%d pairs of steps compared; not of two known model families: %d pairs of models. Give one of the two roles another model", pairs, len(items))}
	}
	return DoctorCheck{Name: name, Status: "OK", Message: fmt.Sprintf("%d pairs of steps compared (primary and fallback models); in each of them the checker is of another model family", pairs)}
}

// sameFamilyCheckers returns one line for each pair of models that is not of
// two families, and how many pairs of steps it compared. A swarm that several
// projects share counts once for a workflow.
func sameFamilyCheckers(reg *registry.Registry, setup string) (items []string, pairs int) {
	seen := map[string]bool{}
	for _, p := range reg.ListProjects() {
		sw := reg.GetSwarm(p.SwarmID)
		if sw == nil {
			continue
		}
		for _, wf := range reg.ListWorkflows() {
			key := sw.ID + "\x00" + wf.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			for id, step := range wf.Steps {
				for _, of := range step.IndependentOf {
					checker, author := swarmRole(sw, step.Role), swarmRole(sw, wf.Steps[of].Role)
					if checker == nil || author == nil {
						continue // the swarm lacks a role, so it cannot run these steps
					}
					pairs++
					items = append(items, samePairs(sw.ID+", "+wf.ID+": step "+id+" checks "+of, roleModels(author, setup), roleModels(checker, setup))...)
				}
			}
		}
	}
	sort.Strings(items)
	return items, pairs
}

func samePairs(where string, author, checker []string) []string {
	var out []string
	for _, c := range checker {
		for _, a := range author {
			switch problem, unknown := modelfamily.PairProblem(a, c); {
			case problem == "":
			case strings.TrimSpace(a) == "" || strings.TrimSpace(c) == "":
				out = append(out, where+": a role names no model and none is set for all roles")
			case unknown:
				out = append(out, fmt.Sprintf("%s: the family of %q (%s) or %q (%s) is not known", where, c, modelfamily.Family(c), a, modelfamily.Family(a)))
			default:
				out = append(out, fmt.Sprintf("%s: %q and %q are both %s", where, c, a, modelfamily.Family(a)))
			}
		}
	}
	return out
}

func swarmRole(sw *registry.Swarm, name string) *registry.SwarmRole {
	for i := range sw.Roles {
		if sw.Roles[i].Name == name {
			return &sw.Roles[i]
		}
	}
	return nil
}

// roleModels is what a role can run: its model, or setup when it names none,
// and its fallback.
func roleModels(r *registry.SwarmRole, setup string) []string {
	models := []string{r.Model}
	if r.Model == "" {
		models[0] = setup
	}
	if r.ModelFallback != "" && r.ModelFallback != models[0] {
		models = append(models, r.ModelFallback)
	}
	return models
}
