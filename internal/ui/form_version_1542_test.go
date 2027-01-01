package ui

// GitHub #1542. A config page writes back every field it showed. When the file
// changed after the page was opened (an assistant's change, an applied
// proposal, a second tab), the save undid that change without a word. Found
// at: review; an operator would see it in the console. Regression test at:
// integration (the real pages, handlers and files).

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func openForm1542(t *testing.T, edit page1497, id, action string) url.Values {
	t.Helper()
	rec := httptest.NewRecorder()
	edit(rec, withAdminUI(httptest.NewRequest(http.MethodGet, "/x", nil)), id)
	require.Equal(t, http.StatusOK, rec.Code)
	values := asBrowser1497(formValues(t, rec.Body.String(), action))
	require.NotEmpty(t, values, "no form found")
	return values
}

func postForm1542(save page1497, id string, values url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	save(rec, withAdminUI(req), id)
	return rec
}

func TestConfigForms_ASaveNeverUndoesALaterChange(t *testing.T) {
	root := shippedTree1497(t)
	first := func(dir, ext string) string {
		m, err := filepath.Glob(filepath.Join(root, dir, "*"+ext))
		require.NoError(t, err)
		require.NotEmpty(t, m)
		return strings.TrimSuffix(filepath.Base(m[0]), ext)
	}
	s := server1497(t, root)
	project, swarm, workflow := s.projectReg.ListProjects()[0].ID, first("swarms", ".md"), first("workflows", ".md")
	brief := filepath.Join(root, "projects", project+".md")
	require.NoError(t, os.WriteFile(brief, []byte("---\nprojectId: "+project+"\n---\n\n## Goal\n\nThe first goal.\n\n## Audience\n\nops\n\n## Success criteria\n\nit works\n"), 0o600))

	for _, tc := range []struct {
		name, id, action, file string
		edit, save             page1497
	}{
		{"project YAML", project, "/ui/projects/" + project + "/config", "projects/" + project + ".yaml", s.ProjectConfigEdit, s.ProjectConfigSave},
		{"project form", project, "/ui/projects/" + project + "/config/form", "projects/" + project + ".yaml", s.ProjectConfigFormEdit, s.ProjectConfigFormSave},
		{"project schema", project, "/ui/projects/" + project + "/config/schema", "projects/" + project + ".yaml", s.ProjectSchemaConfigEdit, s.ProjectSchemaConfigSave},
		{"brief", project, "/ui/projects/" + project + "/brief", "projects/" + project + ".md", s.ProjectBriefEdit, s.ProjectBriefSave},
		{"swarm", swarm, "/ui/swarms/" + swarm + "/edit", "swarms/" + swarm + ".md", s.SwarmEdit, s.SwarmSave},
		{"swarm schema", swarm, "/ui/swarms/" + swarm + "/schema", "swarms/" + swarm + ".md", s.SwarmSchemaConfigEdit, s.SwarmSchemaConfigSave},
		{"workflow", workflow, "/ui/workflows/" + workflow + "/edit", "workflows/" + workflow + ".md", s.WorkflowEdit, s.WorkflowSave},
		{"workflow schema", workflow, "/ui/workflows/" + workflow + "/schema", "workflows/" + workflow + ".md", s.WorkflowSchemaConfigEdit, s.WorkflowSchemaConfigSave},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(root, tc.file)
			values := openForm1542(t, tc.edit, tc.id, tc.action)

			// Somebody else changes the file while the page is open.
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			changed := string(raw) + "\n"
			require.NoError(t, os.WriteFile(path, []byte(changed), 0o600))

			rec := postForm1542(tc.save, tc.id, values)
			require.Equal(t, http.StatusConflict, rec.Code)
			require.Contains(t, rec.Body.String(), "changed after you opened the page")
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, changed, string(after), "the refused save wrote the file")

			// The page of the refusal shows the current file, and saves.
			again := asBrowser1497(formValues(t, rec.Body.String(), tc.action))
			rec = postForm1542(tc.save, tc.id, again)
			require.Equal(t, http.StatusOK, rec.Code, errorText1497(rec.Body.String()))
			// So does the page of a save that worked.
			again = asBrowser1497(formValues(t, rec.Body.String(), tc.action))
			require.Equal(t, http.StatusOK, postForm1542(tc.save, tc.id, again).Code)
		})
	}
}

// A change that waits for running tasks is in the file and not yet loaded. The
// editors showed the loaded definition, so the next save wrote the old values
// back over the waiting change.
func TestDefinitionEditors_ShowTheFileNotTheLoadedCopy(t *testing.T) {
	root := shippedTree1497(t)
	s := server1497(t, root)
	for _, tc := range []struct {
		dir, action string
		edit        page1497
	}{
		{"swarms", "/edit", s.SwarmEdit},
		{"workflows", "/edit", s.WorkflowEdit},
		{"projects", "/config/form", s.ProjectConfigFormEdit},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			ext := ".md"
			if tc.dir == "projects" {
				ext = ".yaml"
			}
			files, err := filepath.Glob(filepath.Join(root, tc.dir, "*"+ext))
			require.NoError(t, err)
			var path string
			var lines []string
			at := -1
			for _, f := range files {
				raw, err := os.ReadFile(f)
				require.NoError(t, err)
				lines = strings.Split(string(raw), "\n")
				for i, l := range lines {
					if strings.HasPrefix(l, "displayName:") {
						at, path = i, f
						break
					}
				}
				if at >= 0 {
					break
				}
			}
			require.GreaterOrEqual(t, at, 0, "no file with a display name")
			lines[at] = `displayName: "The waiting change"`
			require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600))
			id := strings.TrimSuffix(filepath.Base(path), ext)
			values := openForm1542(t, tc.edit, id, "/ui/"+tc.dir+"/"+id+tc.action)
			require.Equal(t, "The waiting change", values.Get("displayName"))
		})
	}
}

// A brief that does not parse gave an empty form, and saving it replaced the
// brief with nothing.
func TestProjectBrief_AnUnreadableBriefIsNotAnEmptyForm(t *testing.T) {
	root := shippedTree1497(t)
	s := server1497(t, root)
	id := s.projectReg.ListProjects()[0].ID
	path := filepath.Join(root, "projects", id+".md")
	broken := "---\nprojectId: [\n---\n\n## Goal\n\nMonths of notes.\n"
	require.NoError(t, os.WriteFile(path, []byte(broken), 0o600))
	// A complete form: only the unreadable file may stop this save.
	full := url.Values{}
	for _, f := range []string{"displayName", "description", "goal", "audience", "successCriteria", "outOfScope", "riskCadence"} {
		full.Set(f, "text of "+f)
	}
	rec := postForm1542(s.ProjectBriefSave, id, full)
	require.GreaterOrEqual(t, rec.Code, 400)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, broken, string(after))
}

// GitHub #1548: two saves in one second left one backup, of the later version.
func TestWriteProjectConfigAtomic_TwoBackupsInOneSecondAreBothKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.yaml")
	require.NoError(t, os.WriteFile(path, []byte("id: v0\n"), 0o600))
	kept := map[string]bool{}
	for _, v := range []string{"id: v1\n", "id: v2\n", "id: v3\n"} {
		b, err := writeProjectConfigAtomic(path, []byte(v))
		require.NoError(t, err)
		require.FileExists(t, b)
		kept[b] = true
	}
	require.Len(t, kept, 3)
	for b := range kept {
		raw, err := os.ReadFile(b)
		require.NoError(t, err)
		require.NotEqual(t, "id: v3\n", string(raw))
	}
}
