package agentadmin

import (
	"encoding/json"
	"fmt"

	"vornik.io/vornik/internal/registry"
)

// Preview is one run of a waiting define_workflow change (design part 09,
// correction 2026-12-25, GitHub #992): what would run, on what.
type Preview struct {
	ProjectID string
	Workflow  *registry.Workflow
	ReachHash string // what the approval would grant
	Inputs    json.RawMessage
	Models    []string // the model of each role a step runs, "" for the installation's
	Change    Change
}

// PreviewOf renders the change again on the state of now and says what a
// preview of it runs, or why there is none. The state decides, not the page: a
// role or a tool that is no longer approved refuses here.
func (r *Renderer) PreviewOf(st *State, input json.RawMessage) (*Preview, string, error) {
	ch, err := r.Render(st, VerbDefineWorkflow, input)
	if err != nil {
		return nil, "", err
	}
	if ch.Class == Refused {
		return nil, "the change could not be applied now: " + ch.Reason, nil
	}
	if ch.Class != Widening || len(ch.Grant.Workflows) != 1 {
		return nil, "the change needs no approval any more", nil
	}
	var in DefineWorkflowInput
	if err := decodeStrict(input, &in); err != nil {
		return nil, "", err
	}
	pv := &Preview{Change: ch}
	for id, hash := range ch.Grant.Workflows {
		pv.ReachHash = hash
		pv.ProjectID = ProjectOfWorkflow(id)
		for _, op := range ch.Ops {
			if op.Path != workflowPath(id) {
				continue
			}
			wf, why := parseRenderedWorkflow(op.Content, id)
			if why != "" {
				return nil, why, nil
			}
			pv.Workflow = wf
		}
	}
	p := st.Projects[pv.ProjectID]
	if pv.Workflow == nil || p == nil || p.LoadedSwarm == nil {
		return nil, "the project is not loaded", nil
	}
	if len(pv.Workflow.Broker.Documents()) > 0 {
		return nil, "it takes a document from your assistant, and a preview has none", nil
	}
	if why := previewRoles(st, p, pv); why != "" {
		return nil, why, nil
	}
	if pv.Inputs, err = previewInputs(in); err != nil {
		return nil, "", err
	}
	if why := checkPreviewInputs(pv.Workflow, pv.Inputs); why != "" {
		return nil, "your assistant gave no inputs to try it on", nil
	}
	return pv, "", nil
}

// previewRoles refuses a step that is not a role of the loaded swarm, or whose
// role holds a tool that is not approved now, and collects the models.
func previewRoles(st *State, p *ProjectState, pv *Preview) string {
	roles := map[string]*registry.SwarmRole{}
	for i := range p.LoadedSwarm.Roles {
		roles[p.LoadedSwarm.Roles[i].Name] = &p.LoadedSwarm.Roles[i]
	}
	seen := map[string]bool{}
	for name, step := range pv.Workflow.Steps {
		role := roles[step.Role]
		if step.Type != "agent" || role == nil {
			return fmt.Sprintf("its step %q does not run one of the project's approved roles", name)
		}
		if _, why := allowedRoleTools(st, p, role.Permissions.AllowedTools); why != "" {
			return why
		}
		if !seen[role.Name] {
			seen[role.Name] = true
			pv.Models = append(pv.Models, role.Model)
		}
	}
	return ""
}

// previewInputs is what a preview runs on: the schedule's inputs, else
// preview_inputs, else none.
func previewInputs(in DefineWorkflowInput) (json.RawMessage, error) {
	raw := in.PreviewInputs
	if in.Schedule != nil {
		raw = in.Schedule.Inputs
	}
	if len(raw) == 0 || string(raw) == "null" {
		return json.RawMessage(`{}`), nil
	}
	return canonicalOf(raw)
}

func checkPreviewInputs(wf *registry.Workflow, raw json.RawMessage) string {
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "preview_inputs must be a JSON object"
	}
	schema, err := registry.CompileBrokerSchema("preview_inputs", wf.Broker.InputSchema)
	if err != nil {
		return err.Error()
	}
	if err := schema.Validate(doc); err != nil {
		return "preview_inputs do not match the inputs schema: " + registry.DescribeSchemaFailure(err)
	}
	return ""
}

// refusePreviewInputs is define_workflow's check of the optional field, so the
// assistant hears of a mistake while it can still correct it.
func refusePreviewInputs(wf *registry.Workflow, in DefineWorkflowInput) string {
	if len(in.PreviewInputs) == 0 {
		return ""
	}
	if len(in.PreviewInputs) > maxSchemaBytes {
		return fmt.Sprintf("preview_inputs are over %d bytes", maxSchemaBytes)
	}
	return checkPreviewInputs(wf, in.PreviewInputs)
}
