package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/executor"
	forgeh "vornik.io/vornik/internal/executor/handlers/forge"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/forge/gitlab"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/secrets"
)

// GitHub #1138 (forge-provider-design.md §10.6a): from GitLab's recorded hook of
// an opened merge request to the review on it. The webhook handler, both steps
// and the GitLab provider are real; the server is a fake and the reviewer's
// answer is written here.
func TestGitLabMergeRequest_IsReviewedEndToEnd1138(t *testing.T) {
	t.Setenv("GITLAB_TOKEN_1138", "glpat-test")
	const (
		project = "/api/v4/projects/acme%2Fteam%2Fapp"
		head    = "6319ae3db8fb0e2bd24d1aae064f698ba2ac2609" // the hook's last_commit
	)
	diffs, err := os.ReadFile("../forge/gitlab/testdata/api/mr_diffs.json")
	require.NoError(t, err)
	version := `{"id":7,"head_commit_sha":"` + head + `","base_commit_sha":"b","start_commit_sha":"s","diffs":` + string(diffs) + `}`
	reads := map[string]string{
		project + "/merge_requests/1":            `{"iid":1,"state":"opened","sha":"` + head + `"}`,
		project + "/merge_requests/1/diffs":      string(diffs),
		project + "/merge_requests/1/versions":   "[" + version + "]",
		project + "/merge_requests/1/versions/7": version,
	}
	posted := map[string]map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "")
		if r.Header.Get("PRIVATE-TOKEN") != "glpat-test" {
			t.Errorf("%s %s without the token", r.Method, r.URL)
		}
		if r.Method == http.MethodPost {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			posted[r.URL.EscapedPath()[len(project):]] = body
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":1}`)
			return
		}
		answer, ok := reads[r.URL.EscapedPath()]
		if !ok {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
		_, _ = io.WriteString(w, answer)
	}))
	defer server.Close()
	provider, err := gitlab.New(forgeapi.Config{Provider: "gitlab", GitLab: forgeapi.GitLabConfig{BaseURL: server.URL, TokenEnv: "GITLAB_TOKEN_1138"}})
	require.NoError(t, err)
	gitlab.ClientForTest(provider, server.Client())

	raw, err := os.ReadFile("../forge/gitlab/testdata/hooks/mr_open.json")
	require.NoError(t, err)
	var hook struct{ Body json.RawMessage }
	require.NoError(t, json.Unmarshal(raw, &hook))
	reg, tasks := testWebhookRegistry(t), &mocks.MockTaskRepository{}
	s := NewServer(WithLogger(zerolog.Nop()), WithTaskRepository(tasks), WithProjectRegistry(reg),
		WithWebhookEventRepository(&mockWebhookEventRepo{}), WithForgeClassifier(gitLabClassifier{provider}))
	src, ok := findWebhookSource(reg.GetProject("project-1"), "gitlab")
	require.True(t, ok)
	rec := httptest.NewRecorder()
	s.enqueueVerifiedWebhook(context.Background(), rec, reg.GetProject("project-1"), src, hook.Body, "delivery-1")
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	task := tasks.LastCall.Task

	detector, err := secrets.NewMultiDetector(secrets.Config{})
	require.NoError(t, err)
	fetched, err := forgeh.NewFetchDiffHandler(gitLabClassifier{provider}).Execute(context.Background(), executor.SystemStepInput{Task: task})
	require.NoError(t, err)
	require.Contains(t, string(fetched.Result), "+TWO")
	verdict := json.RawMessage(`{"review":{"approved":true,"summary":"Fine.","findings":[
		{"file":"a.txt","line":2,"severity":"minor","title":"case","detail":"why upper case"}]}}`)
	_, err = forgeh.NewPostReviewHandler(gitLabClassifier{provider}, aidisclosure.New(aidisclosure.Config{}, nil)).
		WithSecretsDetector(detector).Execute(context.Background(), executor.SystemStepInput{Task: task, PrevResult: verdict,
		Step:        &registry.WorkflowStep{GatingReviews: true, GroundFindings: true, CheckRun: true},
		StepResults: map[string]json.RawMessage{"fetch_diff": fetched.Result}})
	require.NoError(t, err)

	require.Contains(t, posted["/merge_requests/1/notes"]["body"], "Fine.")
	require.Equal(t, head, posted["/merge_requests/1/approve"]["sha"], "the approval names the commit that was read")
	position, _ := posted["/merge_requests/1/discussions"]["position"].(map[string]any)
	require.Equal(t, "a.txt", position["new_path"])
	require.EqualValues(t, 2, position["new_line"])
	require.NotEmpty(t, posted["/statuses/"+head]["state"])
}
