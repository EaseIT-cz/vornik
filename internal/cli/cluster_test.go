package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// TestClusterStatus_RendersFleet stands up an httptest.Server returning a canned
// /api/v1/cluster payload, runs the command, captures stdout via os.Pipe (the
// same pattern used by TestAdminAudit_TableOutput), and asserts the rendered
// table contains both node instance IDs, the lease worker/holder, the holder
// profile, and the version-skew warning.
func TestClusterStatus_RendersFleet(t *testing.T) {
	payload := clusterStatusResponseCLI{
		Nodes: []clusterNodeCLI{
			{
				InstanceID: "node-alpha",
				Profile:    "worker",
				Version:    "v2026.1.0",
				Address:    "10.0.0.1:8080",
				LastSeen:   "2026-06-12T10:00:00Z",
				Stale:      false,
			},
			{
				InstanceID: "node-beta",
				Profile:    "ui",
				Version:    "v2026.2.0", // different version → skew
				Address:    "10.0.0.2:8080",
				LastSeen:   "2026-06-12T10:00:30Z",
				Stale:      false,
			},
		},
		Leases: []clusterLeaseCLI{
			{
				WorkerID:      "autonomy_manager",
				HolderID:      "node-alpha",
				ExpiresAt:     "2026-06-12T10:01:00Z",
				HolderProfile: "worker",
			},
		},
		VersionSkew: true,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/cluster" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "sk-test")
	clusterStatusJSON = false

	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()

	if err := runClusterStatus(clusterStatusCmd, nil); err != nil {
		_ = w.Close()
		t.Fatalf("runClusterStatus: %v", err)
	}
	_ = w.Close()

	buf := make([]byte, 8192)
	n, _ := r.Read(buf)
	out := string(buf[:n])

	if !strings.Contains(out, "node-alpha") {
		t.Errorf("output missing node-alpha instance ID:\n%s", out)
	}
	if !strings.Contains(out, "node-beta") {
		t.Errorf("output missing node-beta instance ID:\n%s", out)
	}
	if !strings.Contains(out, "autonomy_manager") {
		t.Errorf("output missing lease worker_id:\n%s", out)
	}
	if !strings.Contains(out, "worker") {
		t.Errorf("output missing holder profile:\n%s", out)
	}
	if !strings.Contains(out, "version skew") {
		t.Errorf("output missing version-skew warning:\n%s", out)
	}
}

// TestClusterStatus_EmptyFleet exercises the friendly empty-fleet message.
func TestClusterStatus_EmptyFleet(t *testing.T) {
	payload := clusterStatusResponseCLI{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "sk-test")
	clusterStatusJSON = false

	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()

	if err := runClusterStatus(clusterStatusCmd, nil); err != nil {
		_ = w.Close()
		t.Fatalf("runClusterStatus: %v", err)
	}
	_ = w.Close()

	buf := make([]byte, 4096)
	n, _ := r.Read(buf)
	out := string(buf[:n])

	if !strings.Contains(out, "no nodes registered") {
		t.Errorf("expected empty-fleet message, got:\n%s", out)
	}
}

// GitHub #1549: the route needs an operator's key. The daemon hides it from a
// key of one project (404) and refuses other keys (403); both must say which
// key to use, not "404 page not found".
func TestClusterStatus_ARefusalNamesTheKeyItNeeds(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "404 page not found", code)
		}))
		t.Setenv("VORNIK_API_URL", srv.URL)
		t.Setenv("VORNIK_API_KEY", "sk-project")
		err := runClusterStatus(clusterStatusCmd, nil)
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "admin.allowed_keys") {
			t.Errorf("%d: %v", code, err)
		}
	}
}

// TestClusterStatus_JSONFlag exercises the --json branch.
func TestClusterStatus_JSONFlag(t *testing.T) {
	payload := clusterStatusResponseCLI{
		Nodes: []clusterNodeCLI{
			{InstanceID: "node-gamma", Profile: "all", Version: "v1"},
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "sk-test")
	clusterStatusJSON = true
	defer func() { clusterStatusJSON = false }()

	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()

	if err := runClusterStatus(clusterStatusCmd, nil); err != nil {
		_ = w.Close()
		t.Fatalf("runClusterStatus: %v", err)
	}
	_ = w.Close()

	buf := make([]byte, 4096)
	n, _ := r.Read(buf)
	out := string(buf[:n])

	if !strings.Contains(out, `"instance_id"`) {
		t.Errorf("JSON output missing instance_id field:\n%s", out)
	}
	if !strings.Contains(out, "node-gamma") {
		t.Errorf("JSON output missing node-gamma:\n%s", out)
	}
}
