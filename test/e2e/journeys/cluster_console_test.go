//go:build e2e_journeys

package journeys

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/test/e2e/testbed"
)

// consoleAndWorker is the cluster of the Helm chart: a node with the console
// only, and one that runs the tasks and serves the API and the task pages.
func consoleAndWorker(t *testing.T, scripts []testbed.Script) (console, worker *testbed.World) {
	t.Helper()
	db := testbed.Postgres(t)
	as := func(lines string) func(string) string {
		return func(c string) string { return db.Config(c) + "\nnode:\n" + lines }
	}
	worker = node(t, as("  profile: worker\n  serve_ui: true\n"), scripts)
	worker.UsePostgres(db)
	return node(t, as("  profile: ui\n"), nil), worker
}

// taskRun is the status of a task and of its only run.
func taskRun(t *testing.T, w *testbed.World, id string) (task, run string) {
	t.Helper()
	task, _ = taskStatus(t, w, id)
	all := runs(t, w, id)
	if len(all) != 1 {
		t.Fatalf("runs: %+v, want one", all)
	}
	return task, all[0].Status
}

// GitHub #1573, measured on 2026-12-27: Pause on the console node wrote PAUSED
// over a task that went on running on the worker, and Resume put the running
// task back in the queue.
func TestClusterConsoleLeavesTheWorkersTaskAlone(t *testing.T) {
	t.Parallel()
	s := newShed(t)
	console, worker := consoleAndWorker(t, s.script())
	me := worker.SignIn(t, testbed.Administrator)
	id := worker.CreateTask(t, testbed.Shop, paint+".", "")
	s.waitStarted(t, 1, patience)
	press := func(w *testbed.World, action string) {
		t.Helper()
		if code, body := w.Post(t, me, "/ui/tasks/"+id+"/"+action, nil); code != http.StatusSeeOther {
			t.Fatalf("%s: HTTP %d: %.300s", action, code, body)
		}
	}
	is := func(after, task, run string) {
		t.Helper()
		if gotTask, gotRun := taskRun(t, worker, id); gotTask != task || gotRun != run {
			t.Fatalf("after %s the task is %s and its run %s, want %s and %s", after, gotTask, gotRun, task, run)
		}
	}

	press(console, "pause")
	is("Pause on the console node", "RUNNING", "RUNNING")
	press(worker, "pause")
	is("Pause on the worker", "PAUSED", "PAUSED")
	press(console, "resume")
	is("Resume on the console node", "PAUSED", "PAUSED")
	press(worker, "resume")
	s.waitStarted(t, 2, patience) // the interrupted step runs again
	is("Resume on the worker", "RUNNING", "RUNNING")
	s.open(t)
	if status, body := waitEnd(t, worker, id); status != "COMPLETED" {
		t.Errorf("the task ended %s: %s", status, body)
	}
}

// workerPaths are the paths that the chart's ingress sends to the workers.
func workerPaths(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../../../deployments/helm/vornik/templates/ingress.yaml")
	if err != nil {
		t.Fatal(err)
	}
	list := regexp.MustCompile(`range list ("/[^}]*) }}`).FindSubmatch(raw)
	if list == nil {
		t.Fatal("the chart's ingress has no list of the workers' paths")
	}
	return strings.Fields(strings.ReplaceAll(string(list[1]), `"`, ""))
}

// GitHub #1574: behind one address with the routes of the chart's ingress, a
// signed-in person opens the console, the task page and what its pages ask of
// the API, and gets the file that a task made on the worker's disk.
func TestClusterConsoleBehindOneAddress(t *testing.T) {
	t.Parallel()
	console, worker := consoleAndWorker(t, []testbed.Script{{Marker: paint,
		Steps: savedShell("mkdir -p artifacts/out && echo blue > artifacts/out/colour.txt"), Final: testbed.Answer("The fence is blue.")}})
	proxy := func(w *testbed.World) http.Handler {
		u, err := url.Parse(w.URL)
		if err != nil {
			t.Fatal(err)
		}
		return httputil.NewSingleHostReverseProxy(u)
	}
	toConsole, toWorker, paths := proxy(console), proxy(worker), workerPaths(t)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range paths {
			if r.URL.Path == p || strings.HasPrefix(r.URL.Path, p+"/") {
				toWorker.ServeHTTP(w, r)
				return
			}
		}
		toConsole.ServeHTTP(w, r)
	}))
	defer front.Close()

	me := worker.SignIn(t, testbed.Administrator)
	id := worker.CreateTask(t, testbed.Shop, paint+".", "")
	if status, body := waitEnd(t, worker, id); status != "COMPLETED" {
		t.Fatalf("the task ended %s: %s", status, body)
	}
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	open := func(path string) (string, int) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, front.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range me.Cookies {
			req.AddCookie(c)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			t.Fatal(err)
		}
		return string(body), resp.StatusCode
	}
	for _, path := range []string{"/ui/", "/ui/projects/" + testbed.Shop, "/ui/admin/health/cluster", "/api/v1/projects"} {
		if _, code := open(path); code != http.StatusOK {
			t.Errorf("%s: HTTP %d", path, code)
		}
	}
	page, code := open("/ui/tasks/" + id)
	link := regexp.MustCompile(`/ui/artifacts/[A-Za-z0-9_-]+`).FindString(page)
	if code != http.StatusOK || link == "" {
		t.Fatalf("the task page: HTTP %d, link to its file %q", code, link)
	}
	if body, code := open(link); code != http.StatusOK || !strings.Contains(body, "blue") {
		t.Errorf("the task's file: HTTP %d, %.200q", code, body)
	}
}
