package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub #1206: with no workspace root, the Artifacts page names both ways to
// set one and how to find the config file, not one install kind's file name.
func TestProjectArtifacts1206_UnsetRootNamesBothFixes(t *testing.T) {
	s := &Server{}
	rec := httptest.NewRecorder()
	s.ProjectArtifacts(rec, httptest.NewRequest(http.MethodGet, "/ui/projects/p1/artifacts", nil), "p1")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"runtime.project_workspace_path", "VORNIK_DATA_DIR", "vornikctl config show --provenance"} {
		if !strings.Contains(body, want) {
			t.Errorf("the message lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "vornik.yaml") {
		t.Errorf("the message names vornik.yaml, which is wrong for a quickstart install: %s", body)
	}
}
