package agentadmin

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"vornik.io/vornik/internal/registry"
)

// unwrapStoredEgress accepts the egress object show_workflow returns
// ({"artifacts": [...], "output": "result.json", "schema": {...}}) where
// define_workflow takes the bare schema, so an agent can send back what it
// read (GitHub #1178). It returns why the object cannot be taken; a bare
// schema is left as it is.
func unwrapStoredEgress(in *DefineWorkflowInput) (why string) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(in.Egress, &fields) != nil {
		return "" // checkEgressSchema says what is wrong
	}
	if _, isStored := fields["schema"]; !isStored || fields["properties"] != nil {
		return ""
	}
	delete(fields, "type") // an agent's attempt to satisfy the bare-schema rule
	rest, err := json.Marshal(fields)
	if err != nil {
		return err.Error()
	}
	var stored registry.BrokerEgress
	dec := json.NewDecoder(bytes.NewReader(rest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&stored); err != nil {
		return "egress looks like the object show_workflow returns, but " + strings.TrimPrefix(err.Error(), "json: ") + "; send that object as it was, or only its schema"
	}
	switch {
	case stored.Output != "" && stored.Output != "result.json":
		return "egress.output is " + stored.Output + "; a workflow defined here always returns result.json"
	case stored.MaxBytes != 0 || stored.Provenance != "":
		return "egress.max_bytes and egress.provenance are set by the operator and cannot be sent; leave them out"
	case len(in.Artifacts) > 0 && len(stored.Artifacts) > 0 && !slices.Equal(in.Artifacts, stored.Artifacts):
		return "artifacts and egress.artifacts differ; send the list once"
	}
	if len(in.Artifacts) == 0 {
		in.Artifacts = stored.Artifacts
	}
	in.ExpectsReply = in.ExpectsReply || stored.ExpectsReply
	in.Egress = fields["schema"]
	return ""
}
