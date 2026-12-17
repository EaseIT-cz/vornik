package main

// #1118 step 2: the configuration reference renders a row per key
// (docs-publishing-design.md, Amendment 2026-12-14, "The change" §3): a
// doc-tagged section or list keeps its row and its fields follow it; a
// Default column reads DefaultConfig(); a field of a list element reads
// "per entry"; an untagged key stays off the page.

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

type renderElem1118 struct {
	URL string `yaml:"url" doc:"Server URL."`
}

type renderSection1118 struct {
	Name    string        `yaml:"name" doc:"The name."`
	Timeout time.Duration `yaml:"timeout" doc:"How long to wait."`
	Hidden  string        `yaml:"hidden"`
}

type renderMultiline1118 struct{ v string }

func (m renderMultiline1118) String() string { return m.v }

type renderUntaggedParent1118 struct {
	Child string `yaml:"child" doc:"A documented child."`
}

type renderCfg1118 struct {
	Plain renderUntaggedParent1118 `yaml:"plain"`
	Multi renderMultiline1118      `yaml:"multi" doc:"A multi-line default."`
	Sec   renderSection1118        `yaml:"sec" doc:"A documented section."`
	List  []renderElem1118         `yaml:"list" doc:"A documented list."`
	Flag  bool                     `yaml:"flag" doc:"A flag."`
	Off   bool                     `yaml:"off" doc:"A flag that is off."`
	Empty string                   `yaml:"empty" doc:"No default."`
}

func TestRenderConfig_RowPerKeyWithDefaults_1118(t *testing.T) {
	defaults := renderCfg1118{
		Sec:   renderSection1118{Name: "alpha", Timeout: 30 * time.Second},
		Flag:  true,
		Multi: renderMultiline1118{v: "a\nb"},
	}
	out := renderConfig(reflect.ValueOf(&defaults))

	assert.Contains(t, out, "| Key | Type | Default | Description | Environment override |")
	for _, row := range []string{
		"| `sec` | struct | — | A documented section. | — |",
		"| `sec.name` | string | `alpha` | The name. | — |",
		"| `sec.timeout` | duration | `30s` | How long to wait. | — |",
		"| `list` | list | — | A documented list. | — |",
		"| `list[].url` | string | per entry | Server URL. | — |",
		"| `flag` | bool | `true` | A flag. | — |",
		"| `off` | bool | `false` | A flag that is off. | — |",
		"| `empty` | string | — | No default. | — |",
	} {
		assert.Contains(t, out, row)
	}
	assert.NotContains(t, out, "sec.hidden", "an untagged key is not published")
	// A container with no doc tag has no row; its documented fields do.
	assert.Contains(t, out, "| `plain.child` | string | — | A documented child. | — |")
	assert.NotContains(t, out, "| `plain` |")
	// A default with a newline stays on one table row.
	assert.Contains(t, out, "| `multi` | struct | `a b` | A multi-line default. | — |")
	// A parent row comes before its children.
	assert.Less(t, strings.Index(out, "| `sec` |"), strings.Index(out, "| `sec.name` |"))
	assert.Less(t, strings.Index(out, "| `list` |"), strings.Index(out, "| `list[].url` |"))
}
