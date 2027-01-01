package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/executor"
	forgeh "vornik.io/vornik/internal/executor/handlers/forge"
	forgeapi "vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/forge/gitlab"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/spawn"
)

// GitHub #1137 (forge-provider-design.md §10.5a): from GitLab's recorded hook of
// a labelled issue to the merge request that closes it. The webhook handler, the
// publishing step, git and the GitLab provider are real.

type gitLabClassifier struct{ p *gitlab.Provider }

func (c gitLabClassifier) ClassifyWebhook(_ context.Context, _ string, body []byte) (json.RawMessage, string, bool) {
	job, ok := c.p.ClassifyEvent(nil, body)
	if !ok {
		return nil, "", false
	}
	raw, _ := json.Marshal(job)
	return raw, "fix it", true
}

func (c gitLabClassifier) ForgeProvider(context.Context, string) (forgeapi.ForgeProvider, error) {
	return c.p, nil
}

type clonedWork struct{ dir, sha string }

func (c clonedWork) PublishSource(context.Context, *persistence.Task) (string, string, error) {
	return c.dir, c.sha, nil
}

func TestGitLabLabelledIssue_BecomesAMergeRequestThatClosesIt1137(t *testing.T) {
	t.Setenv("GITLAB_TOKEN_1137", "glpat-test")
	var opened []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "")
		switch r.Method + " " + r.URL.EscapedPath() {
		case "GET /api/v4/projects/acme%2Fteam%2Fapp/merge_requests":
			_, _ = io.WriteString(w, `[]`)
		case "POST /api/v4/projects/acme%2Fteam%2Fapp/merge_requests":
			var mr map[string]any
			_ = json.NewDecoder(r.Body).Decode(&mr)
			opened = append(opened, mr)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"iid":2,"state":"opened","web_url":"https://gitlab.example.org/acme/team/app/-/merge_requests/2"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
		}
	}))
	defer server.Close()
	provider, err := gitlab.New(forgeapi.Config{Provider: "gitlab", GitLab: forgeapi.GitLabConfig{BaseURL: server.URL, TokenEnv: "GITLAB_TOKEN_1137"}})
	require.NoError(t, err)
	gitlab.ClientForTest(provider, server.Client())

	raw, err := os.ReadFile("../forge/gitlab/testdata/hooks/issue_update_labeled.json")
	require.NoError(t, err)
	var hook struct{ Body json.RawMessage }
	require.NoError(t, json.Unmarshal(raw, &hook))

	reg := testWebhookRegistry(t)
	tasks := &mocks.MockTaskRepository{}
	tasks.GetByIdempotencyKeyFunc = func(_ context.Context, _, key string) (*persistence.Task, error) {
		if made := tasks.LastCall.Task; made != nil && made.IdempotencyKey != nil && *made.IdempotencyKey == key {
			return made, nil
		}
		return nil, persistence.ErrNotFound
	}
	s := NewServer(WithLogger(zerolog.Nop()), WithTaskRepository(tasks), WithProjectRegistry(reg),
		WithWebhookEventRepository(&mockWebhookEventRepo{}), WithForgeClassifier(gitLabClassifier{provider}))
	project := reg.GetProject("project-1")
	src, ok := findWebhookSource(project, "gitlab")
	require.True(t, ok)
	for range 2 { // GitLab delivers at least once
		rec := httptest.NewRecorder()
		s.enqueueVerifiedWebhook(context.Background(), rec, project, src, hook.Body, "delivery-1")
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	}
	require.Equal(t, 1, tasks.CallCount.Create)

	work := t.TempDir()
	require.NoError(t, spawn.RegisterWorkspaceRoot(work))
	git := func(dir string, args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		require.NoError(t, err, "%v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	remote, clone := filepath.Join(work, "app.git"), filepath.Join(work, "clone")
	git(work, "init", "-q", "--bare", "-b", "main", remote)
	git(work, "clone", "-q", remote, clone)
	git(clone, "commit", "-q", "--allow-empty", "-m", "seed")
	git(clone, "push", "-q", "origin", "HEAD:main")
	git(clone, "commit", "-q", "--allow-empty", "-m", "the fix")
	h := forgeh.NewOpenChangeRequestHandler(gitLabClassifier{provider}, clonedWork{clone, git(clone, "rev-parse", "HEAD")}, nil, nil, aidisclosure.New(aidisclosure.Config{}, nil))
	_, err = h.Execute(context.Background(), executor.SystemStepInput{Task: tasks.LastCall.Task})
	require.NoError(t, err)
	require.Len(t, opened, 1)
	require.True(t, strings.HasPrefix(opened[0]["description"].(string), "Closes #1."), opened[0]["description"])
	require.True(t, strings.HasPrefix(opened[0]["title"].(string), "Draft: "), opened[0]["title"])
	require.Equal(t, "main", opened[0]["target_branch"])
	require.Contains(t, git(remote, "branch", "--list"), opened[0]["source_branch"])
}
