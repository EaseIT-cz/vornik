package registry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/atomicfile"
	"vornik.io/vornik/internal/configlock"
)

// afterPatchRead runs between a project file's read and its write (tests).
var afterPatchRead = func() {}

// SetProjectAutonomyEnabled updates the autonomy.enabled field for a project
// on disk and in memory. If the config directory is unset (e.g. in tests),
// only the in-memory update is performed. A disk error is returned, and the
// in-memory update is applied all the same, with one exception: on a daemon
// that is not the config writer, switching ON is refused and changes nothing
// (GitHub #1425). Switching OFF always pauses this daemon, because the circuit
// breaker relies on it; the error then says that nothing was saved.
func (r *Registry) SetProjectAutonomyEnabled(projectID string, enabled bool) error {
	r.mu.RLock()
	_, exists := r.projects[projectID]
	configDir := r.configDir
	r.mu.RUnlock()
	if !exists {
		return fmt.Errorf("project %q not found", projectID)
	}

	var saveErr error
	if configDir != "" {
		saveErr = patchProjectAutonomyEnabled(configDir, projectID, enabled)
		if enabled && errors.Is(saveErr, configlock.ErrNotConfigWriter) {
			return saveErr
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	project, exists := r.projects[projectID]
	if !exists { // removed by a reload since
		return fmt.Errorf("project %q not found", projectID)
	}
	// Copy-on-write rather than mutating in place. GetProject /
	// ListProjects hand out these *Project pointers, and the autonomy
	// manager reads p.Autonomy.Enabled on them without holding r.mu
	// (manager.go:280,478). Writing the field in place was therefore a
	// data race against those lock-free reads (bug sweep 2026-06-04).
	// Replacing the map entry with a fresh struct keeps every reader on
	// an immutable snapshot; the swap itself is under the write lock.
	updated := *project
	updated.Autonomy.Enabled = enabled
	r.projects[projectID] = &updated
	return saveErr
}

// patchProjectAutonomyEnabled finds the YAML file for projectID inside
// configDir/projects/ and updates the autonomy.enabled field in place. It
// holds the config-write lock from the read to the write, so an edit made
// from the console in between is not lost (GitHub #1223); no caller may hold
// that lock. A daemon that is not the config writer is refused (GitHub #1425).
func patchProjectAutonomyEnabled(configDir, projectID string, enabled bool) error {
	unlock, err := configlock.LockAsWriter(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	path, data, err := findProjectFile(configDir, projectID)
	if err != nil {
		return err
	}
	afterPatchRead()
	patched, err := patchYAMLAutonomyEnabled(data, enabled)
	if err != nil {
		return fmt.Errorf("failed to patch %s: %w", path, err)
	}
	return writePatchedProject(path, patched)
}

// SubscribeProjectToMCPServer writes PatchProjectAddMCPSubscription to the
// project's file (GitHub #1216). changed is false when the project already
// names server; the caller reloads. It takes the config-write lock as
// patchProjectAutonomyEnabled does.
func SubscribeProjectToMCPServer(configDir, projectID, server string, allowedTools []string) (bool, error) {
	unlock, err := configlock.LockAsWriter(context.Background())
	if err != nil {
		return false, err
	}
	defer unlock()
	path, data, err := findProjectFile(configDir, projectID)
	if err != nil {
		return false, err
	}
	afterPatchRead()
	patched, changed, err := PatchProjectAddMCPSubscription(data, server, allowedTools)
	if err != nil || !changed {
		return false, err
	}
	if err := writePatchedProject(path, patched); err != nil {
		return false, err
	}
	return true, nil
}

// findProjectFile returns the file under configDir/projects whose
// projectId is projectID, and its bytes.
// ProjectFile returns the path and contents of projectID's file under
// configDir/projects.
func ProjectFile(configDir, projectID string) (string, []byte, error) {
	return findProjectFile(configDir, projectID)
}

func findProjectFile(configDir, projectID string) (string, []byte, error) {
	projectsDir := filepath.Join(configDir, "projects")
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		return "", nil, fmt.Errorf("cannot read projects directory: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}
		path := filepath.Join(projectsDir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// Quick pre-check before full parse.
		if !bytes.Contains(data, []byte(projectID)) {
			continue
		}
		var check struct {
			ProjectID string `yaml:"projectId"`
		}
		if err := yaml.Unmarshal(data, &check); err != nil || check.ProjectID != projectID {
			continue
		}
		return path, data, nil
	}
	return "", nil, fmt.Errorf("config file for project %q not found in %s", projectID, projectsDir)
}

// writePatchedProject writes a patched project file after checking it still
// parses as a project file.
func writePatchedProject(path string, patched []byte) error {
	var roundtrip struct {
		ProjectID string `yaml:"projectId"`
	}
	if err := yaml.Unmarshal(patched, &roundtrip); err != nil {
		return fmt.Errorf("patched YAML for %s failed round-trip validation (not written): %w", path, err)
	}
	return atomicfile.Write(path, patched)
}

// preserveBlockScalars walks a yaml.Node tree and explicitly marks multi-line
// ScalarNodes to use LiteralStyle. This prevents yaml.v3's encoder from
// choosing a different style (e.g. double-quoted) for strings that contain
// characters like `:` which are valid inside `|` blocks but not in plain style.
func preserveBlockScalars(node *yaml.Node) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode && strings.Contains(node.Value, "\n") {
		if node.Style == yaml.LiteralStyle || node.Style == yaml.FoldedStyle {
			// already explicit — leave it
		} else {
			node.Style = yaml.LiteralStyle
		}
	}
	for _, child := range node.Content {
		preserveBlockScalars(child)
	}
}

// PatchSwarmAddDispatcherRole appends a "dispatcher" role to the
// frontmatter of a SWARM.md file. Idempotent: re-running on a
// swarm that already has the role is a no-op (returns nil). Used
// by the doctor's --fix path when an operator has set
// telegram.dispatcher_project_id but the chosen project's swarm
// has no dispatcher role.
//
// The added role is a minimal stub:
//
//   - name: dispatcher
//     model: <model>          # the daemon's chat model, for spend attribution
//     runtime:
//     image: "noop:dispatcher"  # dispatcher isn't a containerised agent
//
// runtime.image is required by the registry loader, so we put a
// recognisable noop string. The dispatcher never actually launches
// a container — the role exists so the dashboard's role+model
// aggregation rows align with the swarm catalogue.
//
// As of 2026-05-17 the patcher only accepts `.md` swarm paths.
// The frontmatter is patched in place; the body section is
// preserved byte-for-byte.
//
// It takes the config-write lock as patchProjectAutonomyEnabled does.
func PatchSwarmAddDispatcherRole(swarmPath, model string) error {
	unlock, err := configlock.LockAsWriter(context.Background())
	if err != nil {
		return err
	}
	defer unlock()
	if swarmPath == "" {
		return fmt.Errorf("swarmPath is empty")
	}
	if !strings.HasSuffix(swarmPath, ".md") {
		return fmt.Errorf("patcher accepts only `.md` swarm files (got %s); YAML format was removed 2026-05-17", swarmPath)
	}
	data, err := os.ReadFile(swarmPath)
	if err != nil {
		return fmt.Errorf("read swarm file: %w", err)
	}
	frontmatter, body, err := splitFrontmatter(data, swarmKindLabel, filepath.Base(swarmPath))
	if err != nil {
		return err
	}
	patchedFM, alreadyPresent, err := patchYAMLAddDispatcherRole(frontmatter, model)
	if err != nil {
		return fmt.Errorf("patch swarm frontmatter: %w", err)
	}
	if alreadyPresent {
		return nil
	}
	// Round-trip the patched frontmatter through the SWARM.md
	// parser by reassembling the file. Catches structural damage
	// (broken yaml.Node manipulation, missing required fields)
	// before we overwrite the source.
	reassembled := assembleMarkdown(patchedFM, body)
	if _, err := ParseSwarmMarkdown(reassembled, filepath.Base(swarmPath)); err != nil {
		return fmt.Errorf("patched SWARM.md failed round-trip parse (not written): %w", err)
	}
	return atomicfile.Write(swarmPath, reassembled)
}

// assembleMarkdown rebuilds a SWARM.md / WORKFLOW.md file from a
// patched frontmatter byte buffer + the original body. Caller
// supplies the frontmatter without the surrounding `---` markers;
// this helper adds them back and stitches the body verbatim.
func assembleMarkdown(frontmatter, body []byte) []byte {
	var out []byte
	out = append(out, []byte("---\n")...)
	out = append(out, frontmatter...)
	// Ensure exactly one newline between the YAML and the closing
	// marker — yaml.Marshal may or may not emit a trailing newline.
	if len(frontmatter) > 0 && frontmatter[len(frontmatter)-1] != '\n' {
		out = append(out, '\n')
	}
	out = append(out, []byte("---\n")...)
	if len(body) > 0 {
		out = append(out, body...)
	}
	return out
}

// patchYAMLAddDispatcherRole appends a dispatcher role to the
// roles list in the swarm YAML. Returns alreadyPresent=true when
// a role named "dispatcher" already exists — caller treats that
// as a successful no-op.
func patchYAMLAddDispatcherRole(data []byte, model string) ([]byte, bool, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false, fmt.Errorf("parse YAML: %w", err)
	}
	preserveBlockScalars(&doc)
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, false, fmt.Errorf("unexpected YAML structure")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, false, fmt.Errorf("expected mapping at YAML root")
	}

	rolesNode := yamlMappingValue(root, "roles")
	if rolesNode == nil {
		// No roles list yet — create one. Unusual for a real
		// swarm (the registry validator requires at least one
		// role), but defensively handled.
		rolesNode = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "roles", Tag: "!!str"},
			rolesNode,
		)
	}
	if rolesNode.Kind != yaml.SequenceNode {
		return nil, false, fmt.Errorf("roles is not a YAML sequence")
	}

	// Idempotency: scan existing roles for one named "dispatcher".
	for _, item := range rolesNode.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		if name := yamlMappingValue(item, "name"); name != nil && name.Value == "dispatcher" {
			return data, true, nil
		}
	}

	// Build the new role node. yaml.v3 will choose appropriate
	// styles for the scalars; we explicitly tag the runtime image
	// so a future linter doesn't rewrite it.
	runtimeNode := &yaml.Node{
		Kind: yaml.MappingNode,
		Tag:  "!!map",
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "image", Tag: "!!str"},
			{Kind: yaml.ScalarNode, Value: "noop:dispatcher", Tag: "!!str"},
		},
	}
	roleContent := []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "name", Tag: "!!str"},
		{Kind: yaml.ScalarNode, Value: "dispatcher", Tag: "!!str"},
	}
	if model != "" {
		roleContent = append(roleContent,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "model", Tag: "!!str"},
			&yaml.Node{Kind: yaml.ScalarNode, Value: model, Tag: "!!str"},
		)
	}
	roleContent = append(roleContent,
		&yaml.Node{Kind: yaml.ScalarNode, Value: "runtime", Tag: "!!str"},
		runtimeNode,
	)
	dispatcherRole := &yaml.Node{
		Kind:    yaml.MappingNode,
		Tag:     "!!map",
		Content: roleContent,
	}
	// HeadComment surfaces in the YAML output so an operator
	// reading the file later understands why this role exists.
	dispatcherRole.HeadComment = "added by `vornikctl doctor --fix`: dispatcher cost attribution stub (telegram bot doesn't run as a container)"

	rolesNode.Content = append(rolesNode.Content, dispatcherRole)
	out, err := marshalYAML(&doc, detectYAMLIndent(data))
	if err != nil {
		return nil, false, err
	}
	return out, false, nil
}

// patchYAMLAutonomyEnabled updates autonomy.enabled in raw YAML bytes using
// the yaml.v3 Node API so that all comments and other fields are preserved.
func patchYAMLAutonomyEnabled(data []byte, enabled bool) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("failed to parse YAML: %w", err)
	}
	// Preserve block scalar styles before re-encoding to avoid yaml.v3
	// choosing plain or quoted style for multi-line strings that contain `:`
	// or other characters valid only inside `|` block scalars.
	preserveBlockScalars(&doc)
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, fmt.Errorf("unexpected YAML structure")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("expected mapping at YAML root")
	}

	val := "false"
	if enabled {
		val = "true"
	}

	// Find or create the autonomy: mapping node.
	autonomyNode := yamlMappingValue(root, "autonomy")
	if autonomyNode == nil {
		autonomyNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "autonomy", Tag: "!!str"},
			autonomyNode,
		)
	}

	// Find or create the enabled: scalar within autonomy.
	for i := 0; i+1 < len(autonomyNode.Content); i += 2 {
		if autonomyNode.Content[i].Value == "enabled" {
			autonomyNode.Content[i+1].Value = val
			autonomyNode.Content[i+1].Tag = "!!bool"
			autonomyNode.Content[i+1].Kind = yaml.ScalarNode
			return marshalYAML(&doc, detectYAMLIndent(data))
		}
	}

	// enabled key absent — prepend it inside autonomy.
	autonomyNode.Content = append(
		[]*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "enabled", Tag: "!!str"},
			{Kind: yaml.ScalarNode, Value: val, Tag: "!!bool"},
		},
		autonomyNode.Content...,
	)
	return marshalYAML(&doc, detectYAMLIndent(data))
}

// yamlMappingValue returns the value node for key in a yaml.MappingNode.
func yamlMappingValue(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// detectYAMLIndent returns the indentation width used in data by finding the
// first indented non-empty line. Defaults to 2 if none is found.
func detectYAMLIndent(data []byte) int {
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		spaces := 0
		for _, b := range line {
			if b == ' ' {
				spaces++
			} else {
				break
			}
		}
		if spaces > 0 && spaces <= 8 {
			return spaces
		}
	}
	return 2
}

// marshalYAML encodes a yaml.Node document back to bytes using the given indent.
func marshalYAML(doc *yaml.Node, indent int) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(indent)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// PinSwarmRoleModels returns a swarm file with every role pinned to model:
// `model` set, `modelFallback` and `modelTier` removed (GitHub #1000, public
// agent benchmark design §7.2 step 3). A comparison arm needs exactly one
// model per role: a fallback fires more often for a weaker model and would
// mix a second model into the compared axis, and a tier is resolved at load.
// Comments and the body are kept; the result is round-tripped through the
// swarm parser before it is returned.
func PinSwarmRoleModels(data []byte, model string) ([]byte, error) {
	return PinSwarmRoles(data, model, 0)
}

// PinSwarmRoles pins every role to model and, when minMaxTokens is above
// zero, raises each role's maxTokens below it to it in the same edit; a role
// with a higher cap, or with no cap of its own, keeps it (GitHub #1004,
// agent-quality benchmark design §12.50).
func PinSwarmRoles(data []byte, model string, minMaxTokens int) ([]byte, error) {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, fmt.Errorf("pin swarm: no model given")
	}
	frontmatter, body, err := splitFrontmatter(data, swarmKindLabel, "swarm")
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(frontmatter, &doc); err != nil {
		return nil, fmt.Errorf("pin swarm: parse YAML: %w", err)
	}
	preserveBlockScalars(&doc)
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("pin swarm: expected a mapping at the YAML root")
	}
	roles := yamlMappingValue(doc.Content[0], "roles")
	if roles == nil || roles.Kind != yaml.SequenceNode || len(roles.Content) == 0 {
		return nil, fmt.Errorf("pin swarm: no roles list")
	}
	for _, role := range roles.Content {
		if role.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("pin swarm: a role is not a mapping")
		}
		pinRoleModel(role, model)
		raiseRoleMaxTokens(role, minMaxTokens)
	}
	fm, err := marshalYAML(&doc, detectYAMLIndent(frontmatter))
	if err != nil {
		return nil, err
	}
	out := assembleMarkdown(fm, body)
	if _, err := ParseSwarmMarkdown(out, "swarm.md"); err != nil {
		return nil, fmt.Errorf("pinned swarm failed round-trip parse: %w", err)
	}
	return out, nil
}

// pinRoleModel sets one role mapping's model and drops its fallback and tier.
func pinRoleModel(role *yaml.Node, model string) {
	kept := role.Content[:0]
	set := false
	for i := 0; i+1 < len(role.Content); i += 2 {
		k, v := role.Content[i], role.Content[i+1]
		switch k.Value {
		case "modelFallback", "modelTier":
			continue
		case "model":
			v.Kind, v.Tag, v.Value, v.Style = yaml.ScalarNode, "!!str", model, 0
			set = true
		}
		kept = append(kept, k, v)
	}
	role.Content = kept
	if !set {
		role.Content = append(role.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "model"},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: model})
	}
}

// raiseRoleMaxTokens sets a role's maxTokens to floor when it is below it.
func raiseRoleMaxTokens(role *yaml.Node, floor int) {
	if floor <= 0 {
		return
	}
	for i := 0; i+1 < len(role.Content); i += 2 {
		if role.Content[i].Value != "maxTokens" {
			continue
		}
		v := role.Content[i+1]
		if n, err := strconv.Atoi(strings.TrimSpace(v.Value)); err == nil && n < floor {
			v.Kind, v.Tag, v.Value, v.Style = yaml.ScalarNode, "!!int", strconv.Itoa(floor), 0
		}
	}
}

// SwarmRoleMaxTokens reads each role's maxTokens from a swarm file, keyed by
// role name; a role without one is absent.
func SwarmRoleMaxTokens(data []byte) (map[string]int, error) {
	frontmatter, _, err := splitFrontmatter(data, swarmKindLabel, "swarm")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Roles []struct {
			Name      string `yaml:"name"`
			MaxTokens *int   `yaml:"maxTokens"`
		} `yaml:"roles"`
	}
	if err := yaml.Unmarshal(frontmatter, &doc); err != nil {
		return nil, fmt.Errorf("swarm role caps: parse YAML: %w", err)
	}
	out := map[string]int{}
	for _, r := range doc.Roles {
		if r.MaxTokens != nil {
			out[r.Name] = *r.MaxTokens
		}
	}
	return out, nil
}

// PatchProjectAddMCPSubscription returns a project file subscribed to the
// daemon server by name, limited to allowedTools (GitHub #1216: the doctor's
// mcp_role_unreachable --fix). An entry for server that exists is left as it
// is, whatever it says (changed is false). allowedTools must not be empty: an
// empty allowed_tools exposes every tool the server advertises.
func PatchProjectAddMCPSubscription(data []byte, server string, allowedTools []string) ([]byte, bool, error) {
	if len(allowedTools) == 0 {
		return nil, false, fmt.Errorf("subscribe %s: no allowed tools given; an empty list exposes every tool", server)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false, fmt.Errorf("failed to parse YAML: %w", err)
	}
	preserveBlockScalars(&doc)
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, false, fmt.Errorf("expected mapping at YAML root")
	}
	root := doc.Content[0]
	mcpNode := yamlMappingValue(root, "mcp")
	if mcpNode == nil {
		mcpNode = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "mcp", Tag: "!!str"}, mcpNode)
	}
	if mcpNode.Kind != yaml.MappingNode {
		return nil, false, fmt.Errorf("mcp is not a mapping")
	}
	servers := yamlMappingValue(mcpNode, "servers")
	if servers == nil {
		servers = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		mcpNode.Content = append(mcpNode.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "servers", Tag: "!!str"}, servers)
	}
	if servers.Kind != yaml.SequenceNode {
		return nil, false, fmt.Errorf("mcp.servers is not a list")
	}
	for _, item := range servers.Content {
		if item.Kind == yaml.MappingNode {
			if n := yamlMappingValue(item, "name"); n != nil && n.Value == server {
				return data, false, nil
			}
		}
	}
	tools := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
	for _, t := range allowedTools {
		tools.Content = append(tools.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: t, Tag: "!!str"})
	}
	servers.Content = append(servers.Content, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "name", Tag: "!!str"}, {Kind: yaml.ScalarNode, Value: server, Tag: "!!str"},
		{Kind: yaml.ScalarNode, Value: "allowed_tools", Tag: "!!str"}, tools,
	}})
	AllowMCPToolsInProjectList(root, server, allowedTools)
	out, err := marshalYAML(&doc, detectYAMLIndent(data))
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// AllowMCPToolsInProjectList adds a server's tools to the project file's
// permissions.allowedTools, and reports whether it changed. That list narrows
// every role (GitHub #1275), so a subscription without this would reach none.
// A project without the list restricts nothing and is left as it is.
func AllowMCPToolsInProjectList(root *yaml.Node, server string, tools []string) bool {
	perms := yamlMappingValue(root, "permissions")
	if perms == nil || perms.Kind != yaml.MappingNode {
		return false
	}
	list := yamlMappingValue(perms, "allowedTools")
	if list == nil || list.Kind != yaml.SequenceNode || len(list.Content) == 0 {
		return false
	}
	var have []string
	for _, n := range list.Content {
		have = append(have, n.Value)
	}
	changed := false
	for _, t := range tools {
		if name := "mcp__" + server + "__" + t; !agenttools.AllowlistAdmits(have, name) {
			list.Content = append(list.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: name, Tag: "!!str"})
			have = append(have, name)
			changed = true
		}
	}
	return changed
}

// ScraperReadOnlyTools are the bundled scraper's tools a project is
// subscribed to by default (GitHub #1216, operator decision 2026-12-21):
// reads only. web_screenshot takes a host path and web_submit writes forms.
// The shipped templates render the same list; a test pins the two together.
var ScraperReadOnlyTools = []string{"web_fetch", "ical_events", "encode_image"}

// Project copies (GitHub #1225): one repoint over the reference keys
// ProjectFileWorkflowRefs reads, and one over the step keys
// StepWorkflowRefs reads, so the patch and the read cannot disagree.

// projectWorkflowRefPaths are the project-file keys that name a workflow;
// "[]" marks a list, matching ProjectFileWorkflowRefs.
var projectWorkflowRefPaths = [][]string{
	{"defaultWorkflowId"},
	{"adaptiveCandidateWorkflows", "[]"},
	{"webhooks", "sources", "[]", "workflow_id"},
	{"webhooks", "sources", "[]", "reply_workflow_id"},
	{"webhooks", "sources", "[]", "change_request_workflow_id"},
	{"webhooks", "sources", "[]", "ci_workflow_id"},
	{"github_app", "reply_workflow_id"},
	{"github_app", "pr_review_workflow_id"},
	{"github_app", "ci_workflow_id"},
	{"forge", "ci", "success_workflow_id"},
	{"autonomy", "workflow_id"},
}

// stepWorkflowRefPaths are the keys under each step that name a workflow,
// matching StepWorkflowRefs.
var stepWorkflowRefPaths = [][]string{
	{"delegated_workflow"},
	{"target_workflow"},
	{"branches", "[]", "workflow"},
	{"initial_task", "workflow"},
}

// RepointProjectWorkflowRefs rewrites each reference to src in a project
// file to dst and returns how many it rewrote; nothing else changes.
func RepointProjectWorkflowRefs(data []byte, src, dst string) ([]byte, int, error) {
	return repointYAML(data, func(root *yaml.Node) int {
		n := 0
		for _, path := range projectWorkflowRefPaths {
			n += replaceScalarsAt(root, path, src, dst)
		}
		return n
	})
}

// RepointProjectSwarm rewrites a project file's swarmId from src to dst.
func RepointProjectSwarm(data []byte, src, dst string) ([]byte, int, error) {
	return repointYAML(data, func(root *yaml.Node) int {
		return replaceScalarsAt(root, []string{"swarmId"}, src, dst)
	})
}

// RepointStepWorkflowRefs rewrites each step reference to src in a
// workflow's front matter to dst.
func RepointStepWorkflowRefs(frontmatter []byte, src, dst string) ([]byte, int, error) {
	return repointYAML(frontmatter, func(root *yaml.Node) int {
		steps := yamlMappingValue(root, "steps")
		if steps == nil || steps.Kind != yaml.MappingNode {
			return 0
		}
		n := 0
		for i := 1; i < len(steps.Content); i += 2 {
			for _, path := range stepWorkflowRefPaths {
				n += replaceScalarsAt(steps.Content[i], path, src, dst)
			}
		}
		return n
	})
}

func repointYAML(data []byte, apply func(root *yaml.Node) int) ([]byte, int, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, 0, fmt.Errorf("failed to parse YAML: %w", err)
	}
	preserveBlockScalars(&doc)
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, 0, fmt.Errorf("expected mapping at YAML root")
	}
	n := apply(doc.Content[0])
	if n == 0 {
		return data, 0, nil
	}
	out, err := marshalYAML(&doc, detectYAMLIndent(data))
	return out, n, err
}

// replaceScalarsAt sets each scalar at path ("[]" = every list item) whose
// value is src to dst, and returns how many it set.
func replaceScalarsAt(node *yaml.Node, path []string, src, dst string) int {
	if node == nil {
		return 0
	}
	if len(path) == 0 {
		if node.Kind == yaml.ScalarNode && node.Value == src {
			node.Value = dst
			return 1
		}
		return 0
	}
	if path[0] == "[]" {
		if node.Kind != yaml.SequenceNode {
			return 0
		}
		n := 0
		for _, item := range node.Content {
			n += replaceScalarsAt(item, path[1:], src, dst)
		}
		return n
	}
	if node.Kind != yaml.MappingNode {
		return 0
	}
	return replaceScalarsAt(yamlMappingValue(node, path[0]), path[1:], src, dst)
}
