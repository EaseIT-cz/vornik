package ui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/ui/assetschema"
)

// GitHub #1432. In every schema form, a setting for which left out and zero
// differ keeps both: a chosen zero is written even where its parent block is
// absent, and one that was left blank is not.
func TestSchemaForms1432_AChosenZeroReachesTheFile(t *testing.T) {
	examined := 0
	check := func(name string, s assetschema.AssetSchema) {
		for _, f := range s.Fields() {
			if !f.ZeroIsChoice {
				continue
			}
			examined++
			raw := "0"
			if f.IsBool() {
				raw = "false"
			}
			bind := func(value string) string {
				values, _ := assetschema.BindForm(s, func(p string) string {
					if p == f.Path {
						return value
					}
					return ""
				})
				out, err := applyYAMLPatches([]byte("keep: 1\n"), schemaPatches(s, values))
				require.NoError(t, err)
				return string(out)
			}
			leaf := f.Path[strings.LastIndex(f.Path, ".")+1:]
			assert.Contains(t, bind(raw), leaf+": "+raw, name+" "+f.Path)
			assert.NotContains(t, bind(""), leaf+":", name+" "+f.Path)
		}
	}
	for name, s := range map[string]assetschema.AssetSchema{
		"project": assetschema.ProjectSchema(), "swarm": assetschema.SwarmSchema(), "workflow": assetschema.WorkflowSchema(),
	} {
		check(name, s)
		for _, c := range s.Collections {
			check(name+"."+c.Path, c.ItemSchema)
		}
	}
	// config_assistant_enabled in all three, pedantic and block_long_at_score
	// in the project, delegationAllowed in a role.
	assert.GreaterOrEqual(t, examined, 6)
}

// The project form offered false or true only, so a save switched the
// configuration assistant off for a project that had left it alone.
func TestProjectSchemaForm1432_UnsetStaysUnset(t *testing.T) {
	root := writeFormFixture(t)
	server, _ := formServer(t, root)
	path := filepath.Join(root, "projects", "form-demo.yaml")

	// A browser submits the option the page selected.
	save := func() string {
		t.Helper()
		page := httptest.NewRecorder()
		server.ProjectSchemaConfigEdit(page, httptest.NewRequest(http.MethodGet, "/projects/form-demo/config/schema", nil), "form-demo")
		v := baselineSchemaValues()
		v.Set("config_assistant_enabled", selected1432(t, page.Body.String(), "config_assistant_enabled"))
		rec := httptest.NewRecorder()
		server.ProjectSchemaConfigSave(rec, postSchema(v), "form-demo")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		saved, err := os.ReadFile(path)
		require.NoError(t, err)
		return string(saved)
	}
	first := save()
	assert.NotContains(t, first, "config_assistant_enabled")

	// Switched off in the file: a save keeps it off.
	require.NoError(t, os.WriteFile(path, []byte(first+"\nconfig_assistant_enabled: false\n"), 0o644))
	require.NoError(t, server.projectReg.Load(root))
	assert.Contains(t, save(), "config_assistant_enabled: false")
}

// selected1432 is the value of the option a rendered list selects, the first
// one when none is marked, as in a browser.
func selected1432(t *testing.T, page, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `name="`+name+`"`)
	require.True(t, ok, "no field "+name)
	list, _, _ := strings.Cut(rest, "</select>")
	options := strings.Split(list, "<option ")[1:]
	require.NotEmpty(t, options, name)
	chosen := options[0]
	for _, o := range options {
		if strings.Contains(o, " selected") {
			chosen = o
		}
	}
	value, _, _ := strings.Cut(strings.TrimPrefix(chosen, `value="`), `"`)
	return value
}

// The swarm form did not load the switch, so the page never showed the file's
// value: a save would have changed it.
func TestSwarmSchemaForm1432_KeepsTheAssistantSwitch(t *testing.T) {
	for _, line := range []string{"", "config_assistant_enabled: false\n", "config_assistant_enabled: true\n"} {
		root := writeSwarmFixture(t)
		path := filepath.Join(root, "swarms", "edit-swarm.md")
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(raw), "swarmId: edit-swarm\n", "swarmId: edit-swarm\n"+line, 1)), 0o644))
		server, _ := swarmEditServer(t, root)

		page := httptest.NewRecorder()
		server.SwarmSchemaConfigEdit(page, httptest.NewRequest(http.MethodGet, "/swarms/edit-swarm/schema", nil), "edit-swarm")
		v := url.Values{}
		v.Set("displayName", "Editable Swarm")
		v.Set("leadRole", "lead")
		v.Set("config_assistant_enabled", selected1432(t, page.Body.String(), "config_assistant_enabled"))
		setRole(v, 0, leadRoleFields())
		setRole(v, 1, coderRoleFields())
		rec := httptest.NewRecorder()
		server.SwarmSchemaConfigSave(rec, postSwarmSchema("edit-swarm", v), "edit-swarm")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		saved, err := os.ReadFile(path)
		require.NoError(t, err)
		if line == "" {
			assert.NotContains(t, string(saved), "config_assistant_enabled")
		} else {
			assert.Contains(t, string(saved), line)
		}
	}
}
