package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/projectarchive"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1670: ProjectArchive audit row + bad body / bad grace refusals.
func TestProjectArchiveAuditAndRefusals1670(t *testing.T) {
	setup := func(t *testing.T) (*Server, *stubAdminAuditRepo) {
		t.Helper()
		dir := t.TempDir()
		file := filepath.Join(dir, "projects", "alpha.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
		require.NoError(t, os.WriteFile(file, []byte("projectId: alpha\n"), 0o600))
		reg := registry.New()
		registry.SeedForTest(reg, map[string]*registry.Project{"alpha": {ID: "alpha"}})
		svc := &projectarchive.LifecycleService{
			ConfigDir: dir,
			Patcher:   func(c []byte, _ []projectarchive.PatchOp) ([]byte, error) { return c, nil },
			Reload:    func(context.Context) error { return nil },
		}
		audit := &stubAdminAuditRepo{}
		s := &Server{logger: zerolog.Nop(), projectRegistry: reg, archiveService: svc, adminAuditRepo: audit}
		return s, audit
	}
	do := func(s *Server, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/projects/alpha/archive", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		s.ProjectArchive(rec, authDisabledReq(req), "alpha")
		return rec
	}
	t.Run("success writes one project.archive audit row with extras", func(t *testing.T) {
		s, audit := setup(t)
		rec := do(s, `{"grace":"7d","reason":"end of contract"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Len(t, audit.rows, 1)
		require.Equal(t, "project.archive", audit.rows[0].Action)
		require.Equal(t, "alpha", audit.rows[0].Target)
		require.Contains(t, audit.rows[0].After, `"grace":"168h0m0s"`)
		require.Contains(t, audit.rows[0].After, `"reason":"end of contract"`)
	})
	t.Run("bad body refused 400, no audit", func(t *testing.T) {
		s, audit := setup(t)
		rec := do(s, `{malformed`)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, audit.rows)
	})
	t.Run("bad grace refused 400, no audit", func(t *testing.T) {
		s, audit := setup(t)
		rec := do(s, `{"grace":"not-a-duration"}`)
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, audit.rows)
	})
}
