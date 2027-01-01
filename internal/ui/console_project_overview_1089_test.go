package ui

// GitHub #1089, proposal 1 (design 13, "Update — 2026-12-12: the project
// page leads with its state"): the project overview opens with a status
// line, the tasks that need a person and recent tasks; configuration moves
// to /ui/projects/{id}/settings. Found at: production (the #1089 audit
// measured the task status about 1,850 px down a 5,396 px page). Regression
// test at: integration (the console handler, rendered HTML). Lower because:
// page position on production data is not reproducible in CI; order in the
// rendered HTML is what places a section on screen.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
)

// withMCPServer gives the fixture project one MCP server, so the MCP panel
// renders and its placement can be checked.
func withMCPServer(srv *Server) {
	p := srv.projectReg.GetProject("p1")
	p.MCP.Servers = append(p.MCP.Servers, registry.MCPServerConfig{Name: "files", Transport: "stdio", Command: "true"})
}

func TestProjectStatusLine_1089(t *testing.T) {
	cases := []struct {
		name string
		in   projectStatusInput
		want string
	}{
		{"archived wins over failures", projectStatusInput{Archived: true, RecentFailed: 2, Total: 9, NextRun: "in 12m 0s"}, "Archived"},
		{"running counts leased", projectStatusInput{Running: 1, Leased: 2, RecentFailed: 3, Total: 9}, "Running 3"},
		{"recent failures", projectStatusInput{RecentFailed: 2, Total: 9}, "2 failed in the last 24 hours"},
		{"more than five failures", projectStatusInput{RecentFailed: 5, RecentFailedMore: true, Total: 9}, "More than 5 failed in the last 24 hours"},
		{"no tasks yet", projectStatusInput{}, "No tasks yet"},
		{"idle", projectStatusInput{Total: 4}, "Idle"},
		{"autonomy suffix", projectStatusInput{Total: 4, NextRun: "in 12m 0s"}, "Idle · next run in 12m 0s"},
		{"due now suffix", projectStatusInput{Total: 4, NextRun: "due now"}, "Idle · next run due now"},
	}
	for _, c := range cases {
		if got := projectStatusLine(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// overviewTaskRepo answers the three task reads the overview makes: the
// awaiting statuses, the failures of the last 24 hours, and the task list.
// An old failure is returned only to a read without the 24-hour window, so
// it appears on the page only if the window is missing.
func overviewTaskRepo(awaitingInput, recentFailed int) *mocks.MockTaskRepository {
	now := time.Now()
	return &mocks.MockTaskRepository{
		ListFunc: func(_ context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
			var out []*persistence.Task
			switch {
			case len(f.Statuses) > 0:
				for i := 0; i < awaitingInput && len(out) < f.PageSize; i++ {
					out = append(out, &persistence.Task{ID: "task_wait_" + string(rune('a'+i)), ProjectID: "p1", Status: persistence.TaskStatusAwaitingInput})
				}
			case f.Status != nil && *f.Status == persistence.TaskStatusFailed:
				if f.UpdatedSince == nil || now.Sub(*f.UpdatedSince) > 25*time.Hour || now.Sub(*f.UpdatedSince) < 23*time.Hour {
					out = append(out, &persistence.Task{ID: "task_old_failure", ProjectID: "p1", Status: persistence.TaskStatusFailed})
				}
				for i := 0; i < recentFailed && len(out) < f.PageSize; i++ {
					out = append(out, &persistence.Task{ID: "task_fail_" + string(rune('a'+i)), ProjectID: "p1", Status: persistence.TaskStatusFailed})
				}
			default:
				out = []*persistence.Task{{ID: "task_listed", ProjectID: "p1", Status: persistence.TaskStatusCompleted}}
			}
			return out, nil
		},
		CountByStatusFunc: func(context.Context, string) (map[persistence.TaskStatus]int64, error) {
			return map[persistence.TaskStatus]int64{
				persistence.TaskStatusAwaitingInput: int64(awaitingInput),
				persistence.TaskStatusFailed:        int64(recentFailed + 1),
				persistence.TaskStatusCompleted:     1,
			}, nil
		},
	}
}

func getProjectPage(t *testing.T, srv *Server, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, withAuthOff(withAuthOff(httptest.NewRequest(http.MethodGet, path, nil))))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status %d", path, rec.Code)
	}
	return rec.Body.String()
}

// inOrder fails unless each marker is present and after the one before it.
func inOrder(t *testing.T, page, body string, markers ...string) {
	t.Helper()
	last, lastM := -1, ""
	for _, m := range markers {
		i := strings.Index(body, m)
		if i < 0 {
			t.Errorf("%s: %q is missing", page, m)
			continue
		}
		if i < last {
			t.Errorf("%s: %q comes before %q; the design puts it after", page, m, lastM)
		}
		last, lastM = i, m
	}
}

func TestProjectOverviewLeadsWithState_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.taskRepo = overviewTaskRepo(7, 6)
	withMCPServer(srv)
	body := getProjectPage(t, srv, "/projects/p1")

	inOrder(t, "overview", body,
		`<nav aria-label="Project"`,
		`data-section="status-line"`,
		`data-section="needs-you"`,
		`id="project-status-overview"`,
		`data-section="tasks"`,
		`/panels/spend`,
	)
	if !strings.Contains(body, "More than 5 failed in the last 24 hours") {
		t.Error("overview: the status line does not report the recent failures")
	}
	if !strings.Contains(body, `href="/ui/tasks?project_id=p1&amp;status=AWAITING_INPUT"`) || !strings.Contains(body, "2 more awaiting input") {
		t.Error(`overview: 7 awaiting tasks must show 5 and "2 more awaiting input" linking to the filtered task list`)
	}
	if strings.Count(body, `data-needs-you-task`) != 10 {
		t.Errorf("overview: needs-you shows %d task rows, want 5 waiting and 5 failed", strings.Count(body, `data-needs-you-task`))
	}
	if !strings.Contains(body, `href="/ui/tasks?project_id=p1&status=FAILED">See all failures`) {
		t.Error(`overview: more than 5 recent failures must end in "See all failures" linking to the FAILED task list`)
	}
	if strings.Contains(body, "task_old_failure") {
		t.Error("overview: a failure older than 24 hours is shown; the failure read has no 24-hour window")
	}
	for _, settingsOnly := range []string{"Danger zone", "MCP Servers", `data-section="configuration"`, "Git access", "Workflow wiring", "/panels/swarm", "/panels/retention-preview"} {
		if strings.Contains(body, settingsOnly) {
			t.Errorf("overview: %q belongs on the settings page", settingsOnly)
		}
	}
	if !strings.Contains(body, `href="/ui/projects/p1" aria-current="page"`) {
		t.Error("overview: the tab row does not mark Overview as the current page")
	}
}

func TestProjectSettingsHoldsConfiguration_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.taskRepo = overviewTaskRepo(7, 6)
	withMCPServer(srv)
	srv.retentionPreviewer = fixedPreviewer{}
	body := getProjectPage(t, srv, "/projects/p1/settings")

	for _, want := range []string{"Danger zone", "MCP Servers", "Workflow wiring", `data-section="configuration"`, `hx-get="/ui/projects/p1/panels/swarm"`, `hx-get="/ui/projects/p1/panels/retention-preview"`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings: %q is missing", want)
		}
	}
	for _, overviewOnly := range []string{`data-section="status-line"`, `data-section="needs-you"`, `id="project-status-overview"`, `data-section="tasks"`} {
		if strings.Contains(body, overviewOnly) {
			t.Errorf("settings: %q belongs on the overview", overviewOnly)
		}
	}
	if !strings.Contains(body, `href="/ui/projects/p1/settings" aria-current="page"`) {
		t.Error("settings: the tab row does not mark Settings as the current page")
	}
}

func TestProjectOverviewNeedsYouHiddenWhenEmpty_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.taskRepo = overviewTaskRepo(0, 0)
	body := getProjectPage(t, srv, "/projects/p1")
	if strings.Contains(body, `data-section="needs-you"`) {
		t.Error("overview: needs-you renders with nothing waiting and no recent failure")
	}
	if !strings.Contains(body, ">Idle<") {
		t.Error(`overview: a project with past tasks and nothing active must say "Idle"`)
	}
}

func TestProjectOverviewArchived_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.taskRepo = overviewTaskRepo(1, 2)
	p := srv.projectReg.GetProject("p1")
	p.Lifecycle.Status = "archived"
	p.Lifecycle.ArchivedAt = time.Now().UTC().Format(time.RFC3339)
	p.Lifecycle.ScheduledDeleteAt = time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	body := getProjectPage(t, srv, "/projects/p1")
	inOrder(t, "archived overview", body, "Project archived", `data-section="status-line"`, `data-section="needs-you"`, `data-section="tasks"`)
	if !strings.Contains(body, ">Archived</p>") || strings.Contains(body, "2 failed in the last 24 hours") {
		t.Error(`archived overview: the status line must say "Archived" and not the failure sentence`)
	}
}

// The task list's empty state linked to /ui/projects/{id}#new-task, an
// anchor no element carries; it now links to the new-task page.
func TestTasksEmptyStateLinksToNewTaskPage_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.taskRepo = &mocks.MockTaskRepository{
		ListFunc:          func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil },
		CountByStatusFunc: func(context.Context, string) (map[persistence.TaskStatus]int64, error) { return nil, nil },
	}
	body := getProjectPage(t, srv, "/tasks?project_id=p1")
	if strings.Contains(body, "#new-task") {
		t.Error("the task list's empty state still links to #new-task, which no element carries")
	}
	if !strings.Contains(body, `href="/ui/projects/p1/tasks/new"`) {
		t.Error("the task list's empty state does not link to the project's new-task page")
	}
}

// A status line built without the failures read would say "Idle" about a
// project that may have just failed (code review 147a): when that read
// fails, the overview shows no status line.
func TestProjectOverviewNoStatusLineWhenFailuresUnread_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	repo := overviewTaskRepo(0, 0)
	list := repo.ListFunc
	repo.ListFunc = func(ctx context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
		if f.Status != nil && *f.Status == persistence.TaskStatusFailed {
			return nil, context.DeadlineExceeded
		}
		return list(ctx, f)
	}
	srv.taskRepo = repo
	body := getProjectPage(t, srv, "/projects/p1")
	if strings.Contains(body, `data-section="status-line"`) {
		t.Error("overview: a status line is shown although the recent failures could not be read")
	}
	if !strings.Contains(body, `data-section="tasks"`) {
		t.Error("overview: the task list must still render")
	}
}
