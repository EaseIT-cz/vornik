package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1528: with the project form-demo in other.yaml and the project other in
// form-demo.yaml, saving form-demo on a console page changed other. Found at:
// review, observed at integration. Each editor runs its handler on real files.
func TestProjectFile1528_AnEditorNeverChangesAnotherProject(t *testing.T) {
	form := baselineFormValues()
	form.Set("displayName", "Changed")
	for name, save := range map[string]func(*Server, http.ResponseWriter, string){
		"form": func(s *Server, w http.ResponseWriter, _ string) {
			s.ProjectConfigFormSave(w, postForm(form), "form-demo")
		},
		"all parameters": func(s *Server, w http.ResponseWriter, _ string) {
			s.ProjectSchemaConfigSave(w, postForm(url.Values{"displayName": {"Changed"}}), "form-demo")
		},
		"raw": func(s *Server, w http.ResponseWriter, was string) {
			s.ProjectConfigSave(w, postForm(url.Values{"content": {was + "# changed\n"}}), "form-demo")
		},
		"patch": func(s *Server, w http.ResponseWriter, _ string) {
			if _, err := s.rewriteProjectYAML(context.Background(), "form-demo", "test", func(b []byte) ([]byte, error) { return append(b, "# changed\n"...), nil }); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
			}
		},
		"prune": func(s *Server, w http.ResponseWriter, _ string) {
			if err := s.removeEmptyLifecycleMap(context.Background(), "form-demo"); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := writeFormFixture(t)
			mine, theirs := filepath.Join(root, "projects", "form-demo.yaml"), filepath.Join(root, "projects", "other.yaml")
			text, err := os.ReadFile(mine)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(theirs, text, 0o600))
			other := strings.Replace(string(text), "projectId: form-demo", "projectId: other", 1)
			require.NoError(t, os.WriteFile(mine, []byte(other), 0o600))
			server, _ := formServer(t, root)

			rec := httptest.NewRecorder()
			save(server, rec, other)
			after, err := os.ReadFile(mine)
			require.NoError(t, err)
			if string(after) != other {
				t.Errorf("the project other was changed:\n%s", after)
			}
			if rec.Code < 400 || !strings.Contains(rec.Body.String(), "form-demo.yaml") {
				t.Errorf("HTTP %d does not name the file: %.300s", rec.Code, rec.Body)
			}
		})
	}
}

// Every page gets a project's file from projectFilePath, which asks whose it is.
func TestProjectFile1528_NoPageBuildsThePathItself(t *testing.T) {
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	built := regexp.MustCompile(`"projects",[^\n]*"\.ya?ml"`)
	examined := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "project_file.go" {
			continue
		}
		examined++
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, line := range built.FindAllString(string(src), -1) {
			if !strings.Contains(string(src), "JoinUnder(tmp, "+line) { // the copy that a save is tried on
				t.Errorf("%s builds the path of a project's file: %s", f, line)
			}
		}
	}
	if examined < 50 {
		t.Fatalf("only %d files examined", examined)
	}
}
