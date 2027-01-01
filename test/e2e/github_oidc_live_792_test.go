//go:build e2e_http
// +build e2e_http

package e2e_test

// GitHub #792 (design 27 §8): the live acceptance of companion keys bound to
// a GitHub Actions workflow. Every other test of this feature signs its own
// tokens. This one gets real ID tokens for the job it runs in, and the daemon
// checks them against GitHub's real keys over its production JWKS client.
//
// It runs in .github/workflows/github-oidc-acceptance.yaml, which sets
// githubOIDCLiveEnv and fails on a skip. Without that variable the test says
// that it examined nothing.
//
// No token is printed: a failure shows chosen claims, HTTP statuses and the
// daemon's refusal lines, none of which carries one.

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// githubOIDCLiveEnv is not a VORNIK_* name: testenv.Main unsets those.
const githubOIDCLiveEnv = "E2E_GITHUB_OIDC_LIVE"

type oidcJob792 struct {
	repo, ref, event, workflowRef string
	repoID                        int64
}

// workflowFile is the run's own file: GITHUB_WORKFLOW_REF is
// owner/name/.github/workflows/<file>@<ref>.
func (j oidcJob792) workflowFile(t *testing.T) string {
	t.Helper()
	f, ok := strings.CutPrefix(strings.TrimSuffix(j.workflowRef, "@"+j.ref), j.repo+"/")
	if !ok {
		t.Fatalf("GITHUB_WORKFLOW_REF %q does not start with the repository %q", j.workflowRef, j.repo)
	}
	return f
}

// githubJob792 reads the job from the runner's environment, so the trust is
// built from what an operator knows, not from the token under test.
func githubJob792(t *testing.T) oidcJob792 {
	t.Helper()
	need := func(k string) string {
		v := os.Getenv(k)
		if v == "" {
			t.Fatalf("%s is set but %s is empty: this must run in a GitHub Actions job with `permissions: id-token: write`", githubOIDCLiveEnv, k)
		}
		return v
	}
	need("ACTIONS_ID_TOKEN_REQUEST_URL")
	need("ACTIONS_ID_TOKEN_REQUEST_TOKEN")
	id, err := strconv.ParseInt(need("GITHUB_REPOSITORY_ID"), 10, 64)
	if err != nil {
		t.Fatalf("GITHUB_REPOSITORY_ID is not a number: %v", err)
	}
	return oidcJob792{repo: need("GITHUB_REPOSITORY"), repoID: id, ref: need("GITHUB_REF"),
		event: need("GITHUB_EVENT_NAME"), workflowRef: need("GITHUB_WORKFLOW_REF")}
}

// githubIDToken792 asks GitHub for the job's ID token for one audience.
func githubIDToken792(t *testing.T, audience string) string {
	t.Helper()
	u, err := url.Parse(os.Getenv("ACTIONS_ID_TOKEN_REQUEST_URL"))
	if err != nil {
		t.Fatal("ACTIONS_ID_TOKEN_REQUEST_URL is not a URL")
	}
	q := u.Query()
	q.Set("audience", audience)
	u.RawQuery = q.Encode()
	req, err := http.NewRequest(http.MethodGet, u.String(), nil)
	if err != nil {
		t.Fatal("cannot build the ID token request")
	}
	req.Header.Set("Authorization", "bearer "+os.Getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN"))
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("the ID token request failed: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Value string `json:"value"`
	}
	// The body holds the token: report the status only.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || resp.StatusCode != http.StatusOK || out.Value == "" {
		t.Fatalf("GitHub gave no ID token: HTTP %d", resp.StatusCode)
	}
	return out.Value
}

// logClaims792 records the claims design 27 §1 took from GitHub's
// documentation, and fails where a real token differs from it.
func logClaims792(t *testing.T, tok, audience string, job oidcJob792) {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("the ID token has %d segments, want 3", len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal("the ID token's payload is not base64url")
	}
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal("the ID token's payload is not JSON")
	}
	for claim, want := range map[string]string{
		"iss": "https://token.actions.githubusercontent.com", "aud": audience,
		"repository": job.repo, "repository_id": strconv.FormatInt(job.repoID, 10),
		"ref": job.ref, "job_workflow_ref": job.workflowRef, "event_name": job.event,
	} {
		if got := fmt.Sprint(c[claim]); got != want {
			t.Errorf("claim %s = %q, want %q", claim, got, want)
		} else {
			t.Logf("claim %s = %q", claim, got)
		}
	}
	iat, _ := c["iat"].(float64)
	nbf, _ := c["nbf"].(float64)
	exp, _ := c["exp"].(float64)
	if iat == 0 || nbf == 0 || exp == 0 {
		t.Errorf("iat, nbf and exp must all be set: %v %v %v", iat, nbf, exp)
	}
	t.Logf("lifetime: exp - iat = %.0f s, iat - nbf = %.0f s", exp-iat, iat-nbf)
}

func TestGitHubOIDCLive792_ARealJobIsServedAsItsTrustsKey(t *testing.T) {
	if os.Getenv(githubOIDCLiveEnv) == "" {
		t.Skipf("NOT EXAMINED: the live GitHub Actions OIDC acceptance (#792) needs a real job; run the github-oidc-acceptance workflow, which sets %s", githubOIDCLiveEnv)
	}
	job := githubJob792(t)
	const audience = "https://vornik-oidc-acceptance.invalid"

	base, configsTree := bootCommunityAuthDaemon(t)
	client := &http.Client{Timeout: 30 * time.Second}
	call := func(method, path, bearer string, body any) (int, string) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, base+path, strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}

	// The key. Its secret is in the answer, so a failure shows the status only.
	code, body := call(http.MethodPost, "/api/v1/companion/grant", ce815AdminKey,
		map[string]any{"projectId": e2eStaticProject, "clientKind": "github-actions"})
	var key struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &key); err != nil || code != http.StatusCreated || key.ID == "" {
		t.Fatalf("companion grant: HTTP %d", code)
	}

	trust := func(ref, workflow string) string {
		t.Helper()
		code, body := call(http.MethodPost, "/api/v1/companion/trusts", ce815AdminKey, map[string]any{
			"projectId": e2eStaticProject, "keyId": key.ID, "repository": job.repo, "repositoryId": job.repoID,
			"ref": ref, "workflow": workflow, "events": []string{job.event}, "audience": audience})
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || code != http.StatusCreated || out.ID == "" {
			t.Fatalf("create trust: HTTP %d %s", code, body)
		}
		return out.ID
	}
	untrust := func(id string) {
		t.Helper()
		if code, body := call(http.MethodDelete, "/api/v1/companion/trusts?projectId="+e2eStaticProject+"&id="+id, ce815AdminKey, nil); code != http.StatusNoContent {
			t.Fatalf("remove trust: HTTP %d %s", code, body)
		}
	}
	whoami := func(tok string) (int, string) {
		t.Helper()
		return call(http.MethodPost, "/api/v1/mcp/companion", tok, map[string]any{"jsonrpc": "2.0", "id": 1,
			"method": "tools/call", "params": map[string]any{"name": "whoami", "arguments": map[string]any{}}})
	}
	refusals := func() []string {
		b, err := os.ReadFile(filepath.Join(filepath.Dir(configsTree), "daemon.log"))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, "GitHub Actions token refused") {
				out = append(out, l)
			}
		}
		return out
	}
	served := func(what string) {
		t.Helper()
		code, body := whoami(githubIDToken792(t, audience))
		if code != http.StatusOK || !strings.Contains(body, e2eStaticProject) {
			t.Fatalf("%s: HTTP %d %s, want 200 naming project %s; the daemon's refusals:\n%s",
				what, code, body, e2eStaticProject, strings.Join(refusals(), "\n"))
		}
		t.Logf("%s: HTTP 200 as the bound key", what)
	}
	// A refusal counts only when the log says that no trust matched: a 401 for
	// a bad signature or an unreachable JWKS would prove nothing about claims.
	refused := func(what, aud string) {
		t.Helper()
		before := len(refusals())
		code, body := whoami(githubIDToken792(t, aud))
		if code != http.StatusUnauthorized || strings.Contains(body, e2eStaticProject) {
			t.Errorf("%s: HTTP %d %s, want a 401 that names no project", what, code, body)
			return
		}
		lines := refusals()[before:]
		if len(lines) != 1 || !strings.Contains(lines[0], "no_matching_trust") {
			t.Errorf("%s: want one no_matching_trust refusal, the daemon logged:\n%s", what, strings.Join(lines, "\n"))
			return
		}
		t.Logf("%s: HTTP 401, class no_matching_trust", what)
	}

	logClaims792(t, githubIDToken792(t, audience), audience, job)

	id := trust(job.ref, job.workflowFile(t))
	served("a trust for this repository, ref and workflow file")
	refused("a token for another audience", "https://elsewhere.invalid")
	untrust(id)

	// The API builds job_workflow_ref from the ref, so this trust differs in
	// both claims; the unit tests of internal/auth separate them.
	id = trust(job.ref+"-other", job.workflowFile(t))
	refused("a trust for another ref", audience)
	untrust(id)

	id = trust(job.ref, ".github/workflows/another-workflow.yaml")
	refused("a trust for another workflow file", audience)
	untrust(id)

	// The control: the same job is served again once its own trust is back.
	trust(job.ref, job.workflowFile(t))
	served("the matching trust, made again")
}
