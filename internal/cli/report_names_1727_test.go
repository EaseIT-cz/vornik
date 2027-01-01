package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The regression of GitHub #1727: `vornikctl report` prints for the public tracker
// what the daemon's doctor says, and that names projects as bare words. The names
// come from the files, also from one that does not load.
func TestReport1727_TheConfiguredNamesAreReplaced(t *testing.T) {
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/doctor" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"checks":[{"name":"spend_caps","status":"WARN","message":"acme-payroll: no $ cap",
			"items":["month-end: step 2 of ledger-team has no gate","dial tcp pg.acme.example:5432: refused"]}]}`))
	}))
	defer daemon.Close()
	configs := t.TempDir()
	for file, text := range map[string]string{
		"projects/acme-payroll.yaml": "projectId: [broken", "swarms/ledger-team.md": "", "workflows/month-end.md": "",
	} {
		path := filepath.Join(configs, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("VORNIK_API_URL", daemon.URL)
	t.Setenv("VORNIK_API_KEY", "k")
	t.Setenv("VORNIK_CONFIGS_DIR", configs)
	reportSummary, reportDryRun = "month-end stops", true
	t.Cleanup(func() { reportSummary, reportDryRun = "", false })

	out, err := captureStdoutFn(t, func() error { return runReport(nil, nil) })
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"acme", "month-end", "ledger-team"} {
		if strings.Contains(out, leak) {
			t.Errorf("the public text has %q:\n%s", leak, out)
		}
	}
	for _, keep := range []string{"`spend_caps` = WARN — <project-1>: no $ cap", "step 2 of <swarm-1> has no gate", "dial tcp <host-1>:5432: refused"} {
		if !strings.Contains(out, keep) {
			t.Errorf("the text lost %q:\n%s", keep, out)
		}
	}
}

func TestInstallationNames1727_SaysWhenItCouldNotRead(t *testing.T) {
	if _, err := installationNames(""); err == nil {
		t.Error("no configuration directory, and no word about it")
	}
	if _, err := installationNames(t.TempDir()); err == nil {
		t.Error("no projects directory, and no word about it")
	}
}
