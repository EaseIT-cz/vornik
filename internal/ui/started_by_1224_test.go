package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1224: an admin of a shared project could not see who started a task.
// These tests read the real pages over a real database, as three viewers.

func startedByServer(t *testing.T) *Server {
	t.Helper()
	ctx := context.Background()
	db := sqlitetest.Open(t, filepath.Join(t.TempDir(), "v.db"))
	people := sqlite.NewIdentityRepository(db.DB)
	for id, name := range map[string]string{"user_ada": "Ada <Example>", "user_ben": "Ben Example"} {
		if err := people.CreateUser(ctx, &persistence.User{ID: id, DisplayName: name, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := people.BindIdentity(ctx, &persistence.UserIdentity{ID: "i-" + id, UserID: id, Channel: "github", ExternalID: id, CreatedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	tasks := sqlite.NewTaskRepository(db.DB)
	mission := "mission_1"
	if err := sqlite.NewMissionRepository(db.DB).Create(ctx, &persistence.Mission{ID: mission, ProjectID: "shared", Charter: "c", Model: "m",
		Status: persistence.MissionActive, DailyTokenLimit: 1000, CreatedBy: "user:user_ada", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for id, set := range map[string]func(*persistence.Task){
		"task-ada":     func(k *persistence.Task) { k.CreatedByActor = ptr1224("user:user_ada"); k.GoalOrigin = "ui" },
		"task-mission": func(k *persistence.Task) { k.CreatedByActor = ptr1224("system:mission"); k.MissionID = &mission },
		"task-old":     func(*persistence.Task) {},
	} {
		wf := "wf"
		k := &persistence.Task{ID: id, ProjectID: "shared", WorkflowID: &wf, Status: persistence.TaskStatusFailed,
			CreationSource: persistence.TaskCreationSourceUser, Payload: []byte(`{}`), CreatedAt: time.Now(), UpdatedAt: time.Now(), MaxAttempts: 3, Attempt: 1}
		if id == "task-mission" {
			k.CreationSource = persistence.TaskCreationSourceAutonomous
		}
		set(k)
		if err := tasks.Create(ctx, k); err != nil {
			t.Fatal(id, err)
		}
	}
	return NewServer(WithTaskRepository(tasks), WithIdentityRepository(people), WithAPIKeyRepository(sqlite.NewAPIKeyRepository(db.DB)))
}

func ptr1224(s string) *string { return &s }

func page1224(t *testing.T, srv *Server, path, role, userID string) string {
	t.Helper()
	req := sessionRequest1224(path, role, userID, "shared")
	code, body := get411(req.Context(), t, srv, path)
	if code != http.StatusOK {
		t.Fatalf("%s as %s: %d", path, role, code)
	}
	return body
}

func TestStartedBy1224_ThePageAndTheListShowIt(t *testing.T) {
	srv := startedByServer(t)
	for _, c := range []struct{ viewer, role, user, want string }{
		{"an administrator", "admin", "user_ben", "Ada &lt;Example&gt;"},
		{"a project user", "user", "user_ben", "Another person"},
		{"the person", "user", "user_ada", "You"},
		{"a managed instance's owner", "tenant_admin", "user_ben", "Another person"},
	} {
		detail := page1224(t, srv, "/ui/tasks/task-ada", c.role, c.user)
		if !strings.Contains(detail, "Started by") || !strings.Contains(detail, c.want+", through the console") {
			t.Errorf("%s: the task page does not say %q", c.viewer, c.want)
		}
		list := page1224(t, srv, "/ui/tasks?project_id=shared", c.role, c.user)
		// Once in the table and once on the phone card.
		if n := strings.Count(list, "data-started-by>"+c.want+"<"); n != 2 {
			t.Errorf("%s: the list shows %q %d times, want 2", c.viewer, c.want, n)
		}
		if c.role != "admin" && (strings.Contains(detail+list, "Ada &lt;") || strings.Contains(detail+list, "Ada <")) {
			t.Errorf("%s: a name reached a viewer who may not read accounts", c.viewer)
		}
	}
}

func TestStartedBy1224_MissionLinkIsTheOperators(t *testing.T) {
	srv := startedByServer(t)
	link := `href="/ui/missions/shared/mission_1"`
	if !strings.Contains(page1224(t, srv, "/ui/tasks/task-mission", "admin", "user_ben"), link) {
		t.Error("an administrator gets no link to the mission")
	}
	body := page1224(t, srv, "/ui/tasks/task-mission", "user", "user_ben")
	if strings.Contains(body, link) || !strings.Contains(body, "A mission") {
		t.Error("a project user must read \"A mission\" without a link they may not open")
	}
}

func TestStartedBy1224_AnOldTaskSaysNotRecorded(t *testing.T) {
	if !strings.Contains(page1224(t, startedByServer(t), "/ui/tasks/task-old", "admin", "user_ben"), "Not recorded") {
		t.Error("a task with nothing recorded must say so")
	}
}

// session1224 is a session backend that names the signed-in account.
type session1224 struct{ role, user, project string }

func (session1224) Name() string { return "session" }
func (b session1224) Authenticate(context.Context, auth.Credential) (*auth.Identity, error) {
	projects := []string{b.project}
	if b.role != "user" {
		projects = []string{"*"}
	}
	return &auth.Identity{Backend: "session", Projects: projects, Extra: map[string]any{
		auth.ExtraSessionRole: b.role, auth.ExtraSessionUserID: b.user, auth.ExtraSessionID: "s"}}, nil
}

func sessionRequest1224(path, role, user, project string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(&http.Cookie{Name: "vornik_session", Value: "session"})
	req.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("session"))
	var captured *http.Request
	api.AuthMiddleware(api.AuthConfig{Enabled: true, SessionBackend: session1224{role, user, project}})(
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { captured = r })).ServeHTTP(httptest.NewRecorder(), req)
	return captured
}

// The line stays inside a phone. UI_SHOTS=<dir> also writes the pictures, the
// desktop ones included.
func TestStartedBy1224_FitsAPhone(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv := startedByServer(t)
	mux := http.NewServeMux()
	mux.Handle("/", http.StripPrefix("/ui", srv.Handler()))
	auth := api.AuthMiddleware(api.AuthConfig{Enabled: true, SessionBackend: session1224{"admin", "user_ben", "shared"}})(mux)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: "vornik_session", Value: "session"})
		r.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("session"))
		auth.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	page := phonePageAt(t, chrome, 390)
	for _, width := range []int{390, 1440} {
		if width != 390 {
			if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false}, nil); err != nil {
				t.Fatal(err)
			}
		}
		for name, path := range map[string]string{"task": "/ui/tasks/task-ada", "mission-task": "/ui/tasks/task-mission", "list": "/ui/tasks?project_id=shared"} {
			page.navigate(t, ts.URL+path)
			time.Sleep(300 * time.Millisecond)
			var text string
			page.evalJSON(t, `JSON.stringify(document.querySelector('main').innerText)`, &text)
			if !strings.Contains(strings.ToLower(text), "started by") {
				t.Errorf("%s at %d px does not show who started the task", name, width)
			}
			var fit phoneFit
			page.evalJSON(t, phoneFitJS, &fit)
			if int(fit.VW) != width || fit.SW > fit.VW+1 {
				t.Errorf("%s: %.0f px wide on %d px; widest %+v", name, fit.SW, width, fit.Widest)
			}
			if dir := os.Getenv("UI_SHOTS"); dir != "" {
				var shot struct{ Data []byte }
				if err := page.b.call(page.session, "Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": true}, &shot); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("1224-%s-%d.png", name, width)), shot.Data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
