//go:build e2e_journeys

package journeys

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/test/e2e/testbed"
)

// One project's Slack secret and mailbox password are missing. The daemon did
// not start, and every project was down (production, 2026-12-28 16:29, GitHub
// #1605). It starts now, says which channels are off, and leaves none open.
func TestServicesStartWithoutAProjectsBrokenChannel(t *testing.T) {
	w := testbed.Start(t, testbed.Options{})
	w.Stop()
	project := filepath.Join(w.Configs, "projects", testbed.Shop+".yaml")
	yaml, err := os.ReadFile(project)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, project, string(yaml)+`
slack:
  team_id: T0E2E
  signing_secret_env: E2E_NOT_SET
email:
  imap_host: 127.0.0.1
  imap_username: shop
  imap_password_env: E2E_NOT_SET_EITHER
github_app:
  webhook_secret_env: E2E_NOT_SET
  repo_allowlist: [acme/shop]
`)
	w.StartAgain(t)
	readyAgain(t, w)
	waitTask(t, w, w.CreateTask(t, testbed.Shop, "Say hello", testbed.WorkflowAnswer), "COMPLETED")
	_, body := w.Call(t, http.MethodPost, "/api/v1/doctor", nil, nil)
	for _, want := range []string{"project_channels", "3 of 3 channel(s) are off", "E2E_NOT_SET_EITHER"} {
		if !strings.Contains(body, want) {
			_, check, _ := strings.Cut(body, "project_channels")
			t.Errorf("the doctor does not say %q: %.600s", want, check)
		}
	}
	for _, path := range []string{"/api/v1/slack/webhook", "/api/v1/github-app/webhook"} {
		if status, body := w.CallAs(t, "", http.MethodPost, path, map[string]string{"type": "url_verification", "challenge": "open"}, nil); status < 400 || strings.Contains(body, "open") {
			t.Errorf("%s of a channel that is off answered %d: %.200s", path, status, body)
		}
	}
}
