//go:build e2e_http
// +build e2e_http

package e2e_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1527, found at review: the daemon takes a project's id from inside
// its file, but archiving and deleting take the file from the id. With two
// files that hold each other's project, archiving one project archived the
// other, and deleting one removed the other's file.
func TestArchiveAndDeleteTouchOnlyTheProjectsOwnFile(t *testing.T) {
	const a, b = "e2e-mix-a", "e2e-mix-b"
	db := openDaemonDB1474(t)
	static, err := os.ReadFile(filepath.Join(e2eConfigsTree, "projects", e2eStaticProject+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	path := func(name string) string { return filepath.Join(e2eConfigsTree, "projects", name+".yaml") }
	reload := func() {
		t.Helper()
		if resp, body := doReq(t, http.MethodPost, "/api/v1/config/reload", "application/json", strings.NewReader("{}")); resp.StatusCode != http.StatusOK {
			t.Fatalf("reload: HTTP %d %s", resp.StatusCode, body)
		}
	}
	write := func(file, project, more string) {
		t.Helper()
		text := strings.Replace(string(static), `projectId: "`+e2eStaticProject+`"`, `projectId: "`+project+`"`, 1) + more
		if err := os.WriteFile(path(file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Remove(path(a)); _ = os.Remove(path(b)); reload() })
	write(a, b, "")
	write(b, a, "")
	reload()

	resp, body := doReq(t, http.MethodPost, "/api/v1/projects/"+a+"/archive", "application/json", strings.NewReader("{}"))
	if resp.StatusCode < 400 || !strings.Contains(body, b) {
		t.Errorf("archive: HTTP %d, want a refusal that names %s: %s", resp.StatusCode, b, body)
	}
	if text, err := os.ReadFile(path(a)); err != nil || strings.Contains(string(text), "archived") {
		t.Errorf("archiving %s archived %s (%v)", a, b, err)
	}

	// Archived by hand, and due.
	write(b, a, "lifecycle:\n  status: archived\n  scheduledDeleteAt: \""+time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)+"\"\n")
	reload()
	if _, err := db.Exec(`INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at) VALUES ('t-mix', $1, 'COMPLETED', '{}', $2, $2)`,
		a, persistence.SQLiteTime(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	const kick = "e2e-mix-kick" // its delete-now starts the sweeper, which then finds a
	archivedProjectWithRestriction1474(t, db, kick, time.Now().Add(24*time.Hour))
	doReqTimeout(t, http.MethodPost, "/api/v1/projects/"+kick+"/delete-now", "application/json", strings.NewReader(`{"confirm_restricted":true}`), time.Minute)
	deadline := time.Now().Add(30 * time.Second)
	for n := 0; n == 0; time.Sleep(200 * time.Millisecond) {
		if err := db.QueryRow(`SELECT COUNT(*) FROM admin_audit WHERE target = $1 AND action IN ('project.deleted', 'project.delete.failed')`, a).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the sweeper did not come to the project")
		}
	}
	if _, err := os.Stat(path(a)); err != nil {
		t.Errorf("deleting %s removed the file of %s: %v", a, b, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE id = 't-mix'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("the refused deletion removed records: %d left, %v", n, err)
	}
}
