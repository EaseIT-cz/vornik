package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1497. Two shipped workflows, best-of-n-fix and issue-triage, could
// not be read back after MarshalWorkflowMarkdown: it wrote the branches that
// `attempts` expands to and the schema of a daemon tool, which the load adds
// and a file must not hold. A healing proposal and an import of either was
// refused.
func TestMarshalWorkflow1497_EveryShippedWorkflowReadsBack(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "configs", "workflows", "*.md"))
	if err != nil || len(files) < 20 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	load := func(name string, raw []byte) *Workflow {
		wf, err := ParseWorkflowMarkdown(raw, name)
		if err == nil {
			err = wf.Validate(name)
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return nil
		}
		return wf
	}
	// The writer trims a prompt; nothing else may change.
	trimmedHash := func(wf *Workflow) string {
		for id, s := range wf.Steps {
			s.Prompt = strings.TrimSpace(s.Prompt)
			s.Branches = append([]WorkflowBranch(nil), s.Branches...)
			for i := range s.Branches {
				s.Branches[i].Prompt = strings.TrimSpace(s.Branches[i].Prompt)
			}
			wf.Steps[id] = s
		}
		return wf.Hash()
	}
	for _, f := range files {
		name := filepath.Base(f)
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		wf := load(name, raw)
		if wf == nil {
			continue
		}
		before := wf.Hash()
		out, err := MarshalWorkflowMarkdown(wf)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if wf.Hash() != before {
			t.Errorf("%s: writing it changed the workflow in memory", name)
		}
		if back := load(name, out); back != nil && trimmedHash(back) != trimmedHash(wf) {
			t.Errorf("%s: it reads back as another workflow", name)
		}
	}
}
