package registry

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Prompt replacement for project copies (GitHub #1225; security and tenancy
// design, amendment 2026-12-21, item 5). A prompt is written where it is
// defined: the front matter (`prompt:` on a workflow step, `systemPrompt:` on
// a swarm role) or its `###` subsection. The parser lets a front-matter
// prompt win silently over a subsection, so a prompt defined in both places
// is refused rather than edited where it would not take effect. A line whose
// first non-space character is `#` is refused too: in a subsection it would
// open a new heading and change the section set.

// ReplaceWorkflowStepPrompt sets step's prompt in a WORKFLOW.md file.
func ReplaceWorkflowStepPrompt(content []byte, filename, step, prompt string) ([]byte, error) {
	return replacePromptWhereDefined(content, workflowKindLabel, filename, promptsSectionHeading, step, prompt,
		func(root *yaml.Node) *yaml.Node {
			return yamlMappingValue(yamlMappingValue(yamlMappingValue(root, "steps"), step), "prompt")
		})
}

// ReplaceSwarmRolePrompt sets role's system prompt in a swarm file.
func ReplaceSwarmRolePrompt(content []byte, filename, role, prompt string) ([]byte, error) {
	return replacePromptWhereDefined(content, swarmKindLabel, filename, roleSectionHeading, role, prompt,
		func(root *yaml.Node) *yaml.Node {
			roles := yamlMappingValue(root, "roles")
			if roles == nil || roles.Kind != yaml.SequenceNode {
				return nil
			}
			for _, item := range roles.Content {
				if n := yamlMappingValue(item, "name"); n != nil && n.Value == role {
					return yamlMappingValue(item, "systemPrompt")
				}
			}
			return nil
		})
}

func replacePromptWhereDefined(content []byte, kind, filename, heading, id, prompt string, locate func(*yaml.Node) *yaml.Node) ([]byte, error) {
	for i, line := range strings.Split(prompt, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			return nil, fmt.Errorf("the prompt for %q: line %d, %q, starts with #, which would start a new section; reword the line", id, i+1, strings.TrimSpace(line))
		}
	}
	fm, body, err := splitFrontmatter(content, kind, filename)
	if err != nil {
		return nil, err
	}
	sections, err := extractSections(body, heading, kind, filename)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(fm, &doc); err != nil {
		return nil, fmt.Errorf("failed to parse front matter: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, fmt.Errorf("%s %s: empty front matter", kind, filename)
	}
	node := locate(doc.Content[0])
	_, inSection := sections[id]
	if node != nil && strings.TrimSpace(node.Value) != "" {
		if inSection {
			return nil, fmt.Errorf("the prompt for %q is set both in the front matter and in a section; an admin must remove one first", id)
		}
		preserveBlockScalars(&doc)
		node.Value = prompt
		node.Tag = "!!str"
		node.Style = 0
		if strings.Contains(prompt, "\n") {
			node.Style = yaml.LiteralStyle
		}
		out, err := marshalYAML(&doc, detectYAMLIndent(fm))
		if err != nil {
			return nil, err
		}
		return joinFrontmatterBody(out, body), nil
	}
	newBody, err := replaceMarkdownSubsections(body, heading, map[string]string{id: prompt}, nil)
	if err != nil {
		return nil, err
	}
	return joinFrontmatterBody(fm, newBody), nil
}
