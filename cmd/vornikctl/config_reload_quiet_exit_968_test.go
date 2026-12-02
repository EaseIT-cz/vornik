package main

// #968 (LLD 17, "Registered GitHub App blocks are live", amendment
// 2026-11-30): `vornikctl config reload` with a warning printed the warning,
// then "Error:" with the summary and the whole usage text, so every reload
// after a one-click App onboarding read as a crash. A reload the daemon
// rejected (success: false) printed "reload failed" and exited 0, so a script
// read it as clean (review 810a N1).
// Found at: production (operator, 2026-11-29).

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// runReload runs the real vornikctl `config reload` against a fake daemon
// answering body, and returns its stdout, stderr and exit code.
func runReload(t *testing.T, body string) (string, string, int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/config/reload" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=TestMain")
	cmd.Env = append(os.Environ(),
		"SWARMCTL_TEST_MAIN=1",
		"SWARMCTL_TEST_ARGS=config;reload", // the harness splits argv on semicolons (main_subprocess_test.go)
		"VORNIK_API_URL="+srv.URL,
		"VORNIK_API_KEY=test-key",
	)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	code := 0
	if exitErr, ok := err.(*exec.ExitError); ok {
		code = exitErr.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return stdout.String(), stderr.String(), code
}

func noCrashLines(t *testing.T, out string) {
	t.Helper()
	for _, bad := range []string{"Error:", "Usage:"} {
		if strings.Contains(out, bad) {
			t.Errorf("the reload's exit printed %q, which reads as a crash:\n%s", bad, out)
		}
	}
}

func TestConfigReload968_WarningsExitOneWithoutErrorOrUsage(t *testing.T) {
	stdout, stderr, code := runReload(t, `{"success":true,"timestamp":"t","warnings":["project:p.slack needs a restart"]}`)
	out := stdout + stderr
	if code != 1 {
		t.Errorf("a reload with a warning exited %d, want 1 (#683):\n%s", code, out)
	}
	for _, want := range []string{"warning: project:p.slack needs a restart", "reload applied with 1 warning(s)"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("missing %q on stderr:\n%s", want, out)
		}
	}
	noCrashLines(t, out)
}

func TestConfigReload968_RejectedReloadExitsOne(t *testing.T) {
	stdout, stderr, code := runReload(t, `{"success":false,"timestamp":"t","message":"projects/x.yaml: invalid"}`)
	out := stdout + stderr
	if code != 1 {
		t.Errorf("a rejected reload exited %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(stderr, "reload failed at t: projects/x.yaml: invalid") {
		t.Errorf("the failure is missing from stderr:\n%s", out)
	}
	if strings.Contains(stdout, "reload failed") {
		t.Errorf("stdout carries only a clean reload's line (LLD 17); got:\n%s", stdout)
	}
	noCrashLines(t, out)
}
