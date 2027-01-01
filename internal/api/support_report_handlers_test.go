package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/supportbundle"
)

// supportTaskRepoStub satisfies the full persistence.TaskRepository
// (so it can be passed to WithTaskRepository) by embedding the
// interface — only Get + List are implemented; the rest panic if a
// handler path ever calls them (it doesn't for support-report).
type supportTaskRepoStub struct {
	persistence.TaskRepository
	task *persistence.Task
}

func (s supportTaskRepoStub) Get(_ context.Context, id string) (*persistence.Task, error) {
	if s.task != nil && s.task.ID == id {
		return s.task, nil
	}
	return nil, persistence.ErrNotFound
}
func (s supportTaskRepoStub) List(_ context.Context, _ persistence.TaskFilter) ([]*persistence.Task, error) {
	if s.task == nil {
		return nil, nil
	}
	return []*persistence.Task{s.task}, nil
}

func newSupportTestServer(t *testing.T, taskProject string) *Server {
	t.Helper()
	det, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	return NewServer(
		WithAdminConfig(config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-admin"}}),
		WithTaskRepository(supportTaskRepoStub{
			task: &persistence.Task{ID: "t1", ProjectID: taskProject, CreatedAt: now, UpdatedAt: now},
		}),
		WithSecrets(det, secrets.DefaultCheckpoints()),
	)
}

// withProjectScopeContext stamps an admin key AND a project-scope
// restriction — i.e. a project-scoped admin key.
func withProjectScopeContext(r *http.Request, key string, projects []string) *http.Request {
	ctx := context.WithValue(r.Context(), apiKeyKey, key)
	ctx = context.WithValue(ctx, projectIDKey, projects)
	return r.WithContext(ctx)
}

func TestSupportReport_NonAdmin403(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	req := withAdminKeyContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"task_id":"t1"}`)),
		"sk-user")
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestSupportReport_MethodNotAllowed(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	req := withAdminKeyContext(httptest.NewRequest(http.MethodGet, "/api/v1/support-report", nil), "sk-admin")
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("want 405, got %d", rec.Code)
	}
}

func TestSupportReport_XORValidation(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	for _, body := range []string{`{}`, `{"task_id":"t1","since":"2h"}`} {
		req := withAdminKeyContext(
			httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(body)), "sk-admin")
		rec := httptest.NewRecorder()
		s.SupportReport(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %s: want 400, got %d", body, rec.Code)
		}
	}
}

func TestSupportReport_CrossProjectTask404(t *testing.T) {
	// Task lives in "secret-proj"; caller is scoped to "other-proj".
	s := newSupportTestServer(t, "secret-proj")
	req := withProjectScopeContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"task_id":"t1"}`)),
		"sk-admin", []string{"other-proj"})
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-project task: want 404, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestSupportReport_WindowRequiresGlobalAdmin(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	// Project-scoped admin key → window mode refused.
	req := withProjectScopeContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"since":"2h"}`)),
		"sk-admin", []string{"p1"})
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("window+project-key: want 403, got %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "global admin") {
		t.Errorf("expected global-admin error, got %q", rec.Body.String())
	}
}

// extractBundle reads a gzip tarball response into a name->bytes map.
func extractBundle(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("gzip: %v (len=%d)", err, len(body))
	}
	tr := tar.NewReader(gz)
	out := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		data, _ := io.ReadAll(tr)
		out[hdr.Name] = data
	}
	return out
}

func TestSupportReport_TaskBundleHappyPath(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	req := withAdminKeyContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"task_id":"t1"}`)),
		"sk-admin")
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Errorf("content-type = %q", ct)
	}
	files := extractBundle(t, rec.Body.Bytes())
	for _, want := range []string{"MANIFEST.json", "REDACTION.txt", "task/task.json", "version.txt"} {
		if _, ok := files[want]; !ok {
			t.Errorf("bundle missing %s; have %v", want, keysOf(files))
		}
	}
}

func TestSupportReport_WindowBundleGlobalAdmin(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	// Global admin (no project scope stamped).
	req := withAdminKeyContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"since":"24h"}`)),
		"sk-admin")
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	files := extractBundle(t, rec.Body.Bytes())
	if _, ok := files["window/tasks.json"]; !ok {
		t.Errorf("window bundle missing window/tasks.json; have %v", keysOf(files))
	}
}

func TestSupportReport_BadWindow(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	req := withAdminKeyContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"since":"not-a-time"}`)),
		"sk-admin")
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad window: want 400, got %d", rec.Code)
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestParseTimeOrDuration(t *testing.T) {
	ref := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	got, err := supportbundle.ParseTimeOrDuration("2h", ref)
	if err != nil || !got.Equal(ref.Add(-2*time.Hour)) {
		t.Fatalf("duration: %v %v", got, err)
	}
	got, err = supportbundle.ParseTimeOrDuration("2026-06-20T10:00:00Z", ref)
	if err != nil || got.Hour() != 10 {
		t.Fatalf("rfc3339: %v %v", got, err)
	}
	if _, err := supportbundle.ParseTimeOrDuration("garbage", ref); err == nil {
		t.Fatal("garbage should error")
	}
}

func TestParseWindow_UntilBeforeSince(t *testing.T) {
	_, _, err := parseWindow("2026-06-20T12:00:00Z", "2026-06-20T10:00:00Z")
	if err == nil {
		t.Fatal("until<since should error")
	}
}

// stubOpener satisfies the Server's ArtifactOpener so the opener adapter is
// exercised.
type stubOpener struct{ data []byte }

func (s stubOpener) Open(_ context.Context, _ string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.data)), nil
}

// GitHub #294 (2026-10-08): the bundle's task log came from
// Executor.TaskLogs, which ran podman logs on the request. It is now the
// daemon-held task log (api.HeldTaskLog), redacted like every other file, in
// task/task_log.txt. Pre-fix there is no task_log.txt.
func TestSupportReport_TaskLogIsHeld(t *testing.T) {
	det, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	logSecret := "sk-CONTAINERLOGSECRET0000000000000000000000000000"
	errMsg := "step failed\n--- Container Log ---\ncontainer stderr token=" + logSecret + "\n"
	reg := prometheusNewRegistry()
	s := NewServer(
		WithAdminConfig(config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-admin"}}),
		WithTaskRepository(supportTaskRepoStub{task: &persistence.Task{ID: "t1", ProjectID: "p1", CreatedAt: now, UpdatedAt: now}}),
		WithExecutionRepository(&mocks.MockExecutionRepository{
			GetByTaskIDFunc: func(_ context.Context, id string) (*persistence.Execution, error) {
				return &persistence.Execution{ID: "e1", TaskID: id, ProjectID: "p1", ErrorMessage: &errMsg}, nil
			},
		}),
		WithSecrets(det, secrets.DefaultCheckpoints()),
		WithMetricsRegistry(reg),
	)
	req := withAdminKeyContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"task_id":"t1"}`)),
		"sk-admin")
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	files := extractBundle(t, rec.Body.Bytes())
	if _, ok := files["task/container_logs.txt"]; ok {
		t.Errorf("task/container_logs.txt is gone with #294: the daemon reads no container log on a request")
	}
	cl, ok := files["task/task_log.txt"]
	if !ok {
		t.Fatalf("missing task/task_log.txt; have %v", keysOf(files))
	}
	if !bytes.Contains(cl, []byte("step failed")) {
		t.Errorf("task log does not carry the persisted error:\n%s", cl)
	}
	if bytes.Contains(cl, []byte(logSecret)) {
		t.Errorf("task log secret leaked:\n%s", cl)
	}
	if !bytes.Contains(cl, []byte("[REDACTED:")) {
		t.Errorf("task log not redacted:\n%s", cl)
	}
}

func TestSupportArtifactOpenerAdapter(t *testing.T) {
	a := supportArtifactOpenerAdapter{o: stubOpener{data: []byte("hi")}}
	rc, err := a.Open(context.Background(), "x")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, _ := io.ReadAll(rc)
	if string(got) != "hi" {
		t.Errorf("adapter read = %q", got)
	}
}

func prometheusNewRegistry() *prometheus.Registry { return prometheus.NewRegistry() }

func TestSupportReport_TaskRepoNotWired(t *testing.T) {
	det, _ := secrets.NewMultiDetector(secrets.Config{})
	s := NewServer(
		WithAdminConfig(config.AdminConfig{Enabled: true, AllowedKeys: []string{"sk-admin"}}),
		WithSecrets(det, secrets.DefaultCheckpoints()),
	)
	req := withAdminKeyContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"task_id":"t1"}`)),
		"sk-admin")
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no task repo: want 503, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestRedactedConfigYAML_MapInput(t *testing.T) {
	// A plain map exercises the marshal path without a full Config.
	yml, err := redactedConfigYAML(map[string]any{"password": "hunter2", "name": "ok"})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if strings.Contains(yml, "hunter2") {
		t.Errorf("password leaked:\n%s", yml)
	}
}

// failing1654Writer takes the first 10 bytes and then fails.
type failing1654Writer struct {
	header http.Header
	body   []byte
}

func (f *failing1654Writer) Header() http.Header {
	if f.header == nil {
		f.header = http.Header{}
	}
	return f.header
}
func (f *failing1654Writer) Write(b []byte) (int, error) {
	n := min(10-len(f.body), len(b))
	f.body = append(f.body, b[:n]...)
	return n, errors.New("write failed")
}
func (f *failing1654Writer) WriteHeader(int) {}

// GitHub #1654: a cut-off final copy must surface as an error, not success.
func TestStreamSupportBundle_CopyErrorIsReturned(t *testing.T) {
	res := &supportbundle.Result{
		Files:    map[string][]byte{"a.txt": []byte("hello")},
		Manifest: supportbundle.Manifest{Mode: "window"},
	}
	if _, _, err := streamSupportBundle(&failing1654Writer{}, res); err == nil {
		t.Fatal("expected non-nil error when the final copy fails")
	}
}

// GitHub #1654: max_size above the ceiling is rejected with 400.
func TestSupportReport_MaxSizeAboveCeilingRejected(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	req := withAdminKeyContext(
		httptest.NewRequest(http.MethodPost, "/api/v1/support-report",
			strings.NewReader(`{"since":"1h","max_size":`+strconv.Itoa(defaultSupportMaxSize+1)+`}`)),
		"sk-admin")
	rec := httptest.NewRecorder()
	s.SupportReport(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status: %d, want 400, body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "VALIDATION_ERROR") {
		t.Fatalf("body: %s", rec.Body.String())
	}
}

// GitHub #1654: a bundle that was cut off is not counted, no error text is put
// behind the archive's first part, and the length tells the client.
func TestSupportReport_ACutBundleIsNoSuccess_1654(t *testing.T) {
	s := newSupportTestServer(t, "p1")
	var log bytes.Buffer
	s.logger = zerolog.New(&log)
	w := &failing1654Writer{}
	s.SupportReport(w, withAdminKeyContext(httptest.NewRequest(http.MethodPost, "/api/v1/support-report", strings.NewReader(`{"since":"1h"}`)), "sk-admin"))
	if !strings.Contains(log.String(), "support report was cut off") || strings.Contains(log.String(), "support report generated") {
		t.Errorf("log: %s", log.String())
	}
	if len(w.body) != 10 || bytes.Contains(w.body, []byte("error")) {
		t.Errorf("body = %q, want the first 10 bytes of the archive", w.body)
	}
	if n, _ := strconv.Atoi(w.Header().Get("Content-Length")); n <= 10 {
		t.Errorf("Content-Length = %d, want the size of the whole archive", n)
	}
}
