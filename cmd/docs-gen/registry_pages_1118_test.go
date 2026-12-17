package main

// #1118 step 4: generated references for the project, swarm and workflow
// files (docs-publishing-design.md, Amendment 2026-12-14, "The change" §5):
// Key, Type and Description, deny-by-default, no Default column.

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

type regStep1118 struct {
	Role   string `yaml:"role" doc:"The swarm role that runs this step."`
	Secret string `yaml:"secret"`
}

type regFile1118 struct {
	ID    string        `yaml:"id" doc:"The file's identifier."`
	Steps []regStep1118 `yaml:"steps" doc:"The steps, in order."`
	Note  string        `yaml:"note"`
}

func TestRenderKeyPage_RegistryFile_1118(t *testing.T) {
	out := renderKeyPage("Workflow file reference", "A workflow file declares steps.", reflect.ValueOf(regFile1118{}))
	assert.True(t, strings.HasPrefix(out, "# Workflow file reference\n\nA workflow file declares steps.\n\n"))
	assert.Contains(t, out, "| Key | Type | Description |")
	for _, row := range []string{
		"| `id` | string | The file's identifier. |",
		"| `steps` | list | The steps, in order. |",
		"| `steps[].role` | string | The swarm role that runs this step. |",
	} {
		assert.Contains(t, out, row)
	}
	assert.NotContains(t, out, "secret")
	assert.NotContains(t, out, "note")
	assert.NotContains(t, out, "Default")
}

type regEmpty1118 struct {
	X string `yaml:"x"`
}

func TestRenderKeyPage_NothingDocumentedYet_1118(t *testing.T) {
	out := renderKeyPage("Swarm file reference", "A swarm file declares roles.", reflect.ValueOf(regEmpty1118{}))
	assert.Contains(t, out, "No key of this file is documented yet.")
	assert.NotContains(t, out, "| Key |")
}
