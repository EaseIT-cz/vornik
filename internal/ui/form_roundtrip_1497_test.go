package ui

// GitHub #1497: a form that writes a file must not change what the operator
// did not. Each test takes a file, renders the real page, posts back what a
// browser would post (textareas with CRLF, as HTTP asks), and compares the
// parsed file before and after. Found at: review. Regression test at:
// integration (the handlers and the files of the shipped tree).

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/ui/assetschema"
)

// shippedTree1497 is a copy of the shipped configs, the project templates
// under their real names.
func shippedTree1497(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"projects", "swarms", "workflows"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o755))
		entries, err := os.ReadDir(filepath.Join("../../configs", dir))
		require.NoError(t, err)
		for _, e := range entries {
			raw, err := os.ReadFile(filepath.Join("../../configs", dir, e.Name()))
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(root, dir, strings.TrimSuffix(e.Name(), ".template")), raw, 0o600))
		}
	}
	return root
}

func server1497(t *testing.T, root string, opts ...ServerOption) *Server {
	t.Helper()
	reg := registry.New()
	require.NoError(t, reg.Load(root))
	return NewServer(append([]ServerOption{WithProjectRegistry(reg),
		WithConfigReloader(&reloadingReloader{reg: reg, root: root}),
		WithOnboardingDetector(alreadyOnboardedDetector())}, opts...)...)
}

// asBrowser1497 gives every line break of a value the form HTTP asks for.
func asBrowser1497(v url.Values) url.Values {
	for _, list := range v {
		for i := range list {
			list[i] = strings.ReplaceAll(strings.ReplaceAll(list[i], "\r\n", "\n"), "\n", "\r\n")
		}
	}
	return v
}

type page1497 func(w http.ResponseWriter, r *http.Request, id string)

// resave1497 opens the page and posts it back untouched.
func resave1497(t *testing.T, edit, save page1497, id, action string) {
	t.Helper()
	rec := httptest.NewRecorder()
	edit(rec, withAdminUI(httptest.NewRequest(http.MethodGet, "/x", nil)), id)
	require.Equal(t, http.StatusOK, rec.Code)
	values := asBrowser1497(formValues(t, rec.Body.String(), action))
	require.NotEmpty(t, values, "no form found")
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	save(rec, withAdminUI(req), id)
	require.Less(t, rec.Code, 400, errorText1497(rec.Body.String()))
}

func errorText1497(body string) string {
	if i := strings.Index(body, `bg-red-500/10 px-4 py-3`); i >= 0 {
		return body[i:min(len(body), i+600)]
	}
	return body[:min(len(body), 400)]
}

// parse1497 reads a file as the loader does.
func parse1497(t *testing.T, path string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	base := filepath.Base(path)
	switch filepath.Base(filepath.Dir(path)) {
	case "projects":
		var p registry.Project
		require.NoError(t, yaml.Unmarshal(raw, &p))
		return &p
	case "swarms":
		sw, err := registry.ParseSwarmMarkdown(raw, base)
		require.NoError(t, err)
		return sw
	default:
		wf, err := registry.ParseWorkflowMarkdown(raw, base)
		require.NoError(t, err)
		return wf
	}
}

// diff1497 names every setting that differs, a list left out and an empty one
// being the same.
func diff1497(path string, a, b reflect.Value) []string {
	var out []string
	switch a.Kind() {
	case reflect.Pointer, reflect.Interface:
		if a.IsNil() != b.IsNil() {
			return []string{path + ": set before and not after, or the reverse"}
		}
		if a.IsNil() {
			return nil
		}
		return diff1497(path, a.Elem(), b.Elem())
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			if a.Type().Field(i).IsExported() {
				out = append(out, diff1497(path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i))...)
			}
		}
		return out
	case reflect.Map:
		for _, k := range a.MapKeys() {
			if !b.MapIndex(k).IsValid() {
				out = append(out, path+"["+k.String()+"]: lost")
				continue
			}
			out = append(out, diff1497(path+"["+k.String()+"]", a.MapIndex(k), b.MapIndex(k))...)
		}
		if b.Len() > a.Len() {
			out = append(out, path+": more entries than before")
		}
		return out
	case reflect.Slice:
		if a.Len() != b.Len() {
			return []string{path + ": other length"}
		}
		for i := 0; i < a.Len(); i++ {
			out = append(out, diff1497(path+"[]", a.Index(i), b.Index(i))...)
		}
		return out
	case reflect.String:
		// Blank space at the two ends of a text says nothing.
		x, y := strings.TrimSpace(a.String()), strings.TrimSpace(b.String())
		if x == y {
			return nil
		}
		i := 0
		for i < len(x) && i < len(y) && x[i] == y[i] {
			i++
		}
		return []string{fmt.Sprintf("%s: %q became %q", path, x[i:min(len(x), i+50)], y[i:min(len(y), i+50)])}
	default:
		if !reflect.DeepEqual(a.Interface(), b.Interface()) {
			return []string{path + ": " + short1497(a) + " became " + short1497(b)}
		}
		return nil
	}
}

func short1497(v reflect.Value) string {
	b, _ := yaml.Marshal(v.Interface())
	s := strings.TrimSpace(string(b))
	return s[:min(len(s), 120)]
}

func TestForms1497_AnUntouchedSaveChangesNothing(t *testing.T) {
	forms := map[string][]struct {
		name, action string
		edit, save   func(*Server) page1497
	}{
		"projects": {
			{"form", "/config/form", func(s *Server) page1497 { return s.ProjectConfigFormEdit }, func(s *Server) page1497 { return s.ProjectConfigFormSave }},
			{"schema", "/config/schema", func(s *Server) page1497 { return s.ProjectSchemaConfigEdit }, func(s *Server) page1497 { return s.ProjectSchemaConfigSave }},
			{"raw", "/config", func(s *Server) page1497 { return s.ProjectConfigEdit }, func(s *Server) page1497 { return s.ProjectConfigSave }},
		},
		"swarms": {
			{"form", "/edit", func(s *Server) page1497 { return s.SwarmEdit }, func(s *Server) page1497 { return s.SwarmSave }},
			{"schema", "/schema", func(s *Server) page1497 { return s.SwarmSchemaConfigEdit }, func(s *Server) page1497 { return s.SwarmSchemaConfigSave }},
		},
		"workflows": {
			{"form", "/edit", func(s *Server) page1497 { return s.WorkflowEdit }, func(s *Server) page1497 { return s.WorkflowSave }},
			{"schema", "/schema", func(s *Server) page1497 { return s.WorkflowSchemaConfigEdit }, func(s *Server) page1497 { return s.WorkflowSchemaConfigSave }},
		},
	}
	for dir, list := range forms {
		for _, form := range list {
			root := shippedTree1497(t)
			server := server1497(t, root)
			files, err := filepath.Glob(filepath.Join(root, dir, "*"))
			require.NoError(t, err)
			require.NotEmpty(t, files)
			for _, path := range files {
				id := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), ".md"), ".yaml")
				if strings.Contains(id, ".") {
					continue
				}
				t.Run(dir+"/"+form.name+"/"+id, func(t *testing.T) {
					before := parse1497(t, path)
					resave1497(t, form.edit(server), form.save(server), id, form.action)
					for _, d := range diff1497("", reflect.ValueOf(before), reflect.ValueOf(parse1497(t, path))) {
						t.Error(d)
					}
				})
			}
		}
	}
}

// posted1497 renders one form and gives what a browser would post.
func posted1497(t *testing.T, edit page1497, id, action string) url.Values {
	t.Helper()
	rec := httptest.NewRecorder()
	edit(rec, withAdminUI(httptest.NewRequest(http.MethodGet, "/x", nil)), id)
	require.Equal(t, http.StatusOK, rec.Code)
	return asBrowser1497(formValues(t, rec.Body.String(), action))
}

func post1497(save page1497, id string, v url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	save(rec, withAdminUI(req), id)
	return rec
}

// A project that may use one tool of a server got all of them when the page
// was saved while the server was down: no box to tick, no allowed_tools, and
// that means every tool. The transport of a server that only this project has
// became the first on the list when it was one the list did not have.
func TestForms1497_MCPServersKeepTheirToolsAndTransport(t *testing.T) {
	root := writeFormFixture(t)
	path := filepath.Join(root, "projects", "form-demo.yaml")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append(raw, []byte(`
mcp:
  servers:
    - name: scraper
      allowed_tools: [web_fetch]
    - name: elsewhere
      allowed_tools: [lookup]
    - name: remote
      transport: streamable-http
      url: https://remote.example/mcp
`)...), 0o600))
	down := &fakeMCPSource{servers: []MCPRegistryServer{{Name: "scraper", Transport: "sse", Error: "connection refused"}}}
	server := server1497(t, root, WithMCPFormRegistrySource(down))
	before := parse1497(t, path)
	resave1497(t, server.ProjectConfigFormEdit, server.ProjectConfigFormSave, "form-demo", "/config/form")
	require.Empty(t, diff1497("", reflect.ValueOf(before), reflect.ValueOf(parse1497(t, path))))

	// "Selected only" with nothing ticked cannot be written, so it is refused.
	v := posted1497(t, server.ProjectConfigFormEdit, "form-demo", "/config/form")
	require.Equal(t, "on", v.Get("mcpAllowedTool_scraper_web_fetch"))
	v.Del("mcpAllowedTool_scraper_web_fetch")
	rec := post1497(server.ProjectConfigFormSave, "form-demo", v)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, errorText1497(rec.Body.String()), "has no tool ticked")
	require.Empty(t, diff1497("", reflect.ValueOf(before), reflect.ValueOf(parse1497(t, path))))
}

// A renamed role or step keeps the settings that the page has no field for.
func TestForms1497_ARenameKeepsWhatThePageDoesNotShow(t *testing.T) {
	root := shippedTree1497(t)
	server := server1497(t, root)

	path := filepath.Join(root, "swarms", "dev-swarm.md")
	before := parse1497(t, path).(*registry.Swarm)
	at := -1
	for i, r := range before.Roles {
		if r.OutputSchema != nil && r.Name != before.LeadRole {
			at = i
		}
	}
	require.GreaterOrEqual(t, at, 0)
	v := posted1497(t, server.SwarmSchemaConfigEdit, "dev-swarm", "/schema")
	v.Set(fmt.Sprintf("roles[%d].name", at), "renamed-role")
	rec := post1497(server.SwarmSchemaConfigSave, "dev-swarm", v)
	if rec.Code >= 400 {
		t.Fatal(errorText1497(rec.Body.String()))
	}
	want := before.Roles[at]
	want.Name = "renamed-role"
	require.Empty(t, diff1497("", reflect.ValueOf(want), reflect.ValueOf(parse1497(t, path).(*registry.Swarm).Roles[at])))

	path = filepath.Join(root, "workflows", "research.md")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	wf := parse1497(t, path).(*registry.Workflow)
	entry := wf.Entrypoint
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(raw), "\n  "+entry+":\n", "\n  "+entry+":\n    require_csv:\n      - file: a.csv\n        columns: [x]\n", 1)), 0o600))
	require.NoError(t, server.projectReg.Load(root))
	want2 := parse1497(t, path).(*registry.Workflow).Steps[entry]
	require.NotEmpty(t, want2.RequireCSV)
	v = posted1497(t, server.WorkflowSchemaConfigEdit, "research", "/schema")
	for k, list := range v { // the step and every reference to it
		if len(list) == 1 && list[0] == entry && !strings.HasSuffix(k, wasField) {
			v.Set(k, "renamed_step")
		}
	}
	rec = post1497(server.WorkflowSchemaConfigSave, "research", v)
	if rec.Code >= 400 {
		t.Fatal(errorText1497(rec.Body.String()))
	}
	got := parse1497(t, path).(*registry.Workflow)
	require.NotContains(t, got.Steps, entry)
	require.Empty(t, diff1497("", reflect.ValueOf(want2), reflect.ValueOf(got.Steps["renamed_step"])))
}

// Every setting of the three files, filled in, goes through the real page and
// the real writer; the rules of the loader are left out, since no single file
// can carry every setting. One the page cannot show, or writes differently,
// fails here. Where a list of values is offered, each value is tried, and one
// that is not offered: it may not vanish.
func TestForms1497_EverySettingSurvives(t *testing.T) {
	examined := 0
	check := func(t *testing.T, name string, s assetschema.AssetSchema, doc map[string]any) {
		content, err := yaml.Marshal(doc)
		require.NoError(t, err)
		server := NewServer()
		rec := httptest.NewRecorder()
		server.render(rec, "asset_schema_config.html", ProjectSchemaConfigData{ProjectID: "p", Schema: s, Values: assetschema.CurrentValues(s, doc)})
		v := asBrowser1497(formValues(t, rec.Body.String(), "/config/schema"))
		values, errs := assetschema.BindForm(s, v.Get)
		failed := map[string]bool{}
		for _, e := range errs { // refused with a message: nothing is lost
			failed[e.Path] = true
		}
		out, err := applyYAMLPatches(content, schemaPatches(s, values))
		require.NoError(t, err)
		var after map[string]any
		require.NoError(t, yaml.Unmarshal(out, &after))
		for _, f := range s.Fields() {
			before, there := at1497(doc, f.Path)
			if !there || f.IsBody() || failed[f.Path] {
				continue
			}
			examined++
			got, _ := at1497(after, f.Path)
			require.Equal(t, before, got, name+" "+f.Path)
		}
		if len(errs) == 0 {
			for _, f := range s.Fields() {
				if f.IsBody() {
					drop1497(doc, f.Path)
					drop1497(after, f.Path)
				}
			}
			require.Equal(t, doc, after, name+": the settings without a field")
		}
	}
	filled := func(t *testing.T, root any, s assetschema.AssetSchema, enum int) map[string]any {
		v := reflect.New(reflect.TypeOf(root)).Elem()
		fill1497(v, map[reflect.Type]bool{})
		raw, err := yaml.Marshal(v.Interface())
		require.NoError(t, err)
		var doc map[string]any
		require.NoError(t, yaml.Unmarshal(raw, &doc))
		for _, f := range s.Fields() {
			switch {
			case f.IsEnum() && enum < 0:
				set1497(doc, f.Path, "not-offered")
			case f.IsEnum():
				set1497(doc, f.Path, f.Enum[enum%len(f.Enum)])
			case f.Kind == assetschema.KindDuration:
				set1497(doc, f.Path, "7m")
			}
		}
		return doc
	}
	role, _ := assetschema.SwarmSchema().CollectionByPath("roles")
	step, _ := assetschema.WorkflowSchema().CollectionByPath("steps")
	for _, tc := range []struct {
		name   string
		root   any
		schema assetschema.AssetSchema
	}{
		{"project", registry.Project{}, assetschema.ProjectSchema()},
		{"swarm", registry.Swarm{}, assetschema.SwarmSchema()},
		{"role", registry.SwarmRole{}, role.ItemSchema},
		{"workflow", registry.Workflow{}, assetschema.WorkflowSchema()},
		{"step", registry.WorkflowStep{}, step.ItemSchema},
	} {
		for enum := 0; enum < 6; enum++ {
			check(t, tc.name, tc.schema, filled(t, tc.root, tc.schema, enum))
		}
		doc := filled(t, tc.root, tc.schema, -1)
		rec := httptest.NewRecorder()
		NewServer().render(rec, "asset_schema_config.html", ProjectSchemaConfigData{ProjectID: "p", Schema: tc.schema, Values: assetschema.CurrentValues(tc.schema, doc)})
		v := formValues(t, rec.Body.String(), "/config/schema")
		for _, f := range tc.schema.Fields() {
			if f.IsEnum() && !f.ReadOnly {
				require.Equal(t, "not-offered", v.Get(f.Path), tc.name+" "+f.Path)
			}
		}
	}
	t.Logf("%d settings examined", examined)
	require.Greater(t, examined, 1000)
}

// The guided project form, with every setting of a project filled in.
func TestForms1497_EveryProjectSettingSurvivesTheGuidedForm(t *testing.T) {
	var p registry.Project
	fill1497(reflect.ValueOf(&p).Elem(), map[reflect.Type]bool{})
	p.Autonomy.Mode = "backlog"
	p.Trading.Mode = "live"
	content, err := yaml.Marshal(&p)
	require.NoError(t, err)

	data := ProjectConfigFormData{ProjectID: "p", AutonomyModes: []string{"llm", "cron", "backlog"}, TimezoneOptions: []string{p.Budget.Timezone},
		SwarmOptions: []string{p.SwarmID}, WorkflowOptions: []string{p.DefaultWorkflowID}}
	populateFormFromProject(&data, &p)
	populateMCPSection(&data, nil, &p)
	data.MCPNextCustomIndex = len(data.MCPCustomRows)
	rec := httptest.NewRecorder()
	NewServer().render(rec, "project_config_form.html", data)
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(asBrowser1497(formValues(t, rec.Body.String(), "/config/form")).Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	require.NoError(t, parseFormLF(req))
	overlayFormValuesOntoData(&data, req)
	overlayMCPSection(&data, req)
	out, err := applyYAMLPatches(content, append(buildFormPatches(&data), buildMCPPatches(&data)...))
	require.NoError(t, err)
	var after registry.Project
	require.NoError(t, yaml.Unmarshal(out, &after))
	var before registry.Project
	require.NoError(t, yaml.Unmarshal(content, &before))
	for _, d := range diff1497("", reflect.ValueOf(before), reflect.ValueOf(after)) {
		t.Error(d)
	}
}

func at1497(doc map[string]any, path string) (any, bool) {
	var cur any = doc
	for _, k := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[k]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func parent1497(doc map[string]any, path string) (map[string]any, string) {
	i := strings.LastIndex(path, ".")
	if i < 0 {
		return doc, path
	}
	m, _ := at1497(doc, path[:i])
	parent, _ := m.(map[string]any)
	return parent, path[i+1:]
}

func set1497(doc map[string]any, path, v string) {
	if v == "" { // an offered empty value is the same as unset
		drop1497(doc, path)
		return
	}
	if m, k := parent1497(doc, path); m != nil {
		m[k] = v
	}
}

func drop1497(doc map[string]any, path string) {
	if m, k := parent1497(doc, path); m != nil {
		delete(m, k)
	}
}

// fill1497 gives every setting of v a value that is not its zero.
func fill1497(v reflect.Value, onPath map[reflect.Type]bool) {
	switch v.Kind() {
	case reflect.Pointer:
		if onPath[v.Type().Elem()] {
			return // a recursive type
		}
		v.Set(reflect.New(v.Type().Elem()))
		fill1497(v.Elem(), onPath)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill1497(v.Index(0), onPath)
	case reflect.Map:
		entry := reflect.New(v.Type().Elem()).Elem()
		fill1497(entry, onPath)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(reflect.ValueOf("k").Convert(v.Type().Key()), entry)
	case reflect.Interface:
		v.Set(reflect.ValueOf("free"))
	case reflect.String:
		v.SetString("text")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64, reflect.Int32:
		v.SetInt(7)
	case reflect.Uint, reflect.Uint64, reflect.Uint32:
		v.SetUint(7)
	case reflect.Float64, reflect.Float32:
		v.SetFloat(0.125)
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)))
			return
		}
		if onPath[v.Type()] {
			return
		}
		onPath[v.Type()] = true
		defer delete(onPath, v.Type())
		for i := 0; i < v.NumField(); i++ {
			if f := v.Type().Field(i); f.IsExported() && f.Tag.Get("yaml") != "-" {
				fill1497(v.Field(i), onPath)
			}
		}
	}
}
