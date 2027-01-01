//go:build e2e_http
// +build e2e_http

package e2e_test

import (
	"database/sql"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/projectarchive"
	"vornik.io/vornik/internal/testutil/testenv"
)

// GitHub #1474 (found at review of #1464, 2026-12-26): deleting a project removed
// the records that a person had asked to keep (Art 18), without a word. Each
// surface refuses with the numbers, deletes after the confirmation, and leaves
// who confirmed in the audit log.
func TestProjectDeleteAsksAboutRestrictedRecords_1474(t *testing.T) {
	const wait = projectarchive.DefaultDeleteNowWait + 10*time.Second
	type answer struct {
		refused bool
		text    string
	}
	surfaces := map[string]func(t *testing.T, project string, confirm bool) answer{
		"rest": func(t *testing.T, project string, confirm bool) answer {
			body := ""
			if confirm {
				body = `{"confirm_restricted":true}`
			}
			resp, text := doReqTimeout(t, http.MethodPost, "/api/v1/projects/"+project+"/delete-now", "application/json", strings.NewReader(body), wait)
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusConflict {
				t.Fatalf("delete-now: HTTP %d %s", resp.StatusCode, text)
			}
			return answer{resp.StatusCode == http.StatusConflict, text}
		},
		"console": func(t *testing.T, project string, confirm bool) answer {
			form := url.Values{}
			if confirm {
				form.Set("confirm_restricted", "true")
			}
			resp, text := doReqTimeout(t, http.MethodPost, "/ui/projects/"+project+"/delete-now", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), wait)
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("delete-now: HTTP %d %s", resp.StatusCode, text)
			}
			if !strings.Contains(resp.Header.Get("Location"), "delete_restricted") {
				return answer{false, text}
			}
			_, page := doReq(t, http.MethodGet, resp.Header.Get("Location"), "", nil)
			if !strings.Contains(page, `name="confirm_restricted"`) {
				t.Error("the project page offers no confirmation")
			}
			return answer{true, page}
		},
		"vornikctl": func(t *testing.T, project string, confirm bool) answer {
			args := []string{"project", "delete-now", project}
			if confirm {
				args = append(args, "--confirm-restricted")
			}
			cmd := exec.Command(buildVornikctl(t), args...)
			cmd.Env = testenv.Clean("VORNIK_API_URL="+httpBase, "VORNIK_CONFIG="+e2eConfigFile, "VORNIK_CONFIGS_DIR="+e2eConfigsTree)
			out, err := cmd.CombinedOutput()
			if err != nil && cmd.ProcessState.ExitCode() != 1 {
				t.Fatalf("vornikctl: %v\n%s", err, out)
			}
			return answer{err != nil, string(out)}
		},
	}
	db := openDaemonDB1474(t)
	for name, deleteNow := range surfaces {
		t.Run(name, func(t *testing.T) {
			project := "e2e-1474-" + name
			archivedProjectWithRestriction1474(t, db, project, time.Now().Add(24*time.Hour))

			got := deleteNow(t, project, false)
			if !got.refused || !strings.Contains(got.text, "1 record(s) of 1 person(s)") {
				t.Fatalf("without the confirmation: refused %v, want a refusal with the numbers:\n%.2000s", got.refused, got.text)
			}
			if !projectRecordsLeft1474(t, db, project) {
				t.Fatal("the refused deletion removed the project")
			}

			if got = deleteNow(t, project, true); got.refused {
				t.Fatalf("with the confirmation: refused\n%.2000s", got.text)
			}
			if projectRecordsLeft1474(t, db, project) {
				t.Error("the confirmed deletion left the project")
			}
			var after string
			if err := db.QueryRow(`SELECT after_state FROM admin_audit WHERE action = 'project.deleted' AND target = $1`, project).Scan(&after); err != nil {
				t.Fatalf("project.deleted in the audit log: %v", err)
			}
			for _, want := range []string{`"restricted_people":1`, `"restricted_records":1`, `"restricted_confirmed_by":"`} {
				if !strings.Contains(after, want) {
					t.Errorf("the audit record lacks %s: %s", want, after)
				}
			}
		})
	}

	// The timed deletion never confirms by itself. Another project's delete-now
	// starts the sweeper, which then finds this one past its date.
	t.Run("timed", func(t *testing.T) {
		const due, other = "e2e-1474-timed", "e2e-1474-other"
		archivedProjectWithRestriction1474(t, db, due, time.Now().Add(-time.Hour))
		archivedProjectWithRestriction1474(t, db, other, time.Now().Add(24*time.Hour))
		if got := surfaces["rest"](t, other, true); got.refused {
			t.Fatalf("the other project was not deleted: %s", got.text)
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			log, err := os.ReadFile(filepath.Join(e2eWork, "daemon.log"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(log), "archive-sweeper: this project is due for deletion, but records in it are under a restriction") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the daemon log does not say that the deletion waits")
			}
			time.Sleep(200 * time.Millisecond)
		}
		if !projectRecordsLeft1474(t, db, due) {
			t.Error("the timed deletion removed records under a restriction")
		}
	})
}

func openDaemonDB1474(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// archivedProjectWithRestriction1474 gives the daemon an archived project with one
// task message of a person under a restriction.
func archivedProjectWithRestriction1474(t *testing.T, db *sql.DB, project string, deleteAt time.Time) {
	t.Helper()
	now := persistence.SQLiteTime(time.Now().UTC())
	for _, q := range []string{
		`INSERT INTO data_subjects (id, display_name, created_at, updated_at) VALUES ('s-' || $1, 'Test Person', $2, $2)`,
		`INSERT INTO data_subject_requests (id, subject_id, kind, state, opened_at, updated_at) VALUES ('r-' || $1, 's-' || $1, 'restriction', 'verified', $2, $2)`,
		`INSERT INTO data_subject_restrictions (id, subject_id, request_id, ground, restricted_by, restricted_at) VALUES ('x-' || $1, 's-' || $1, 'r-' || $1, 'art18_1_c', 'test', $2)`,
		`INSERT INTO tasks (id, project_id, status, payload, created_at, updated_at) VALUES ('t-' || $1, $1, 'COMPLETED', '{}', $2, $2)`,
		`INSERT INTO task_messages (id, task_id, author_kind, message_kind, content, created_at) VALUES ('m-' || $1, 't-' || $1, 'operator', 'message', 'words', $2)`,
		`INSERT INTO data_subject_links (subject_id, table_name, row_id, source, confidence, exclusivity, created_at) VALUES ('s-' || $1, 'task_messages', 'm-' || $1, 'operator', 'asserted', 'shared', $2)`,
	} {
		if _, err := db.Exec(q, project, now); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	static, err := os.ReadFile(filepath.Join(e2eConfigsTree, "projects", e2eStaticProject+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	file := strings.Replace(string(static), `projectId: "`+e2eStaticProject+`"`, `projectId: "`+project+`"`, 1) +
		"lifecycle:\n  status: archived\n  scheduledDeleteAt: \"" + deleteAt.UTC().Format(time.RFC3339) + "\"\n"
	if err := os.WriteFile(filepath.Join(e2eConfigsTree, "projects", project+".yaml"), []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	if resp, body := doReq(t, http.MethodPost, "/api/v1/config/reload", "application/json", strings.NewReader("{}")); resp.StatusCode != http.StatusOK {
		t.Fatalf("reload: HTTP %d %s", resp.StatusCode, body)
	}
}

func projectRecordsLeft1474(t *testing.T, db *sql.DB, project string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM task_messages WHERE id = 'm-' || $1`, project).Scan(&n); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(e2eConfigsTree, "projects", project+".yaml"))
	if (n == 1) != (err == nil) {
		t.Fatalf("project %s: message there %v, file there %v", project, n == 1, err == nil)
	}
	return n == 1
}
