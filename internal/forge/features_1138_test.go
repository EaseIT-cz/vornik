package forge_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/forge/github"
	"vornik.io/vornik/internal/forge/gitlab"
)

// GitHub #1138: the public capability matrix says what the providers implement.
func TestCapabilityMatrix1138(t *testing.T) {
	page, err := os.ReadFile("../../docs/public/features/forge.md")
	require.NoError(t, err)
	_, rest, ok := strings.Cut(string(page), "<!-- capability-matrix:start -->")
	require.True(t, ok, "the page has no matrix")
	table, _, ok := strings.Cut(rest, "<!-- capability-matrix:end -->")
	require.True(t, ok)

	want := []string{"| Feature | GitHub | GitLab |", "|---|---|---|"}
	providers := []string{forge.ProviderGitHub, forge.ProviderGitLab}
	require.Equal(t, providers, forge.BuiltProviders(), "a new provider needs a column")
	for _, f := range forge.Features {
		row := "| " + f.Name + " |"
		for _, p := range providers {
			yes, known := forge.Supports(p, f)
			require.True(t, known, p)
			row += map[bool]string{true: " yes |", false: " **no** |"}[yes]
		}
		want = append(want, row)
	}
	require.Equal(t, strings.Join(want, "\n"), strings.TrimSpace(table))

	yes, known := forge.Supports("gitea", forge.Features[0])
	require.False(t, yes || known, "a provider that is not built has nothing")
}

// A new optional interface is a feature of the matrix, or somebody says why not.
func TestEveryOptionalInterfaceIsInTheMatrix1138(t *testing.T) {
	placed := map[string]string{
		"ForgeProvider":    "every provider has it",
		"CIReader":         forge.FeatureCIOutcomes.Name,
		"CheckRunPoster":   forge.FeatureCommitStatus.Name,
		"ThreadReplier":    forge.FeatureThreadReplies.Name,
		"IssueReader":      forge.FeatureReadIssues.Name,
		"IssueWriter":      forge.FeatureWriteIssues.Name,
		"IssueCommenter":   forge.FeatureIssueComments.Name,
		"BranchReader":     forge.FeatureMissionDrafts.Name,
		"DraftReader":      forge.FeatureMissionDrafts.Name,
		"IssueGroomer":     forge.FeatureGrooming.Name,
		"CustomerLiner":    forge.FeatureCustomerLines.Name,
		"AuthorChecker":    "how a comment's author is checked; GitHub says it in the payload",
		"HeadReader":       "a detail of reading the diff; without it the job's own head is used",
		"AutomationReader": "which CI files a mission may not push; without it, .github",
	}
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	found := 0
	for _, f := range files {
		src, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, m := range regexp.MustCompile(`(?m)^type (\w+) interface`).FindAllStringSubmatch(string(src), -1) {
			require.NotEmpty(t, placed[m[1]], "%s: add interface %s to forge.Features or say here why it is none", f, m[1])
			found++
		}
	}
	require.Equal(t, len(placed), found, "an interface named here is gone")
}

// The features without an interface of their own start from an event, so each
// provider must turn that event into work.
func TestEveryProviderClassifiesTheCoreEvents1138(t *testing.T) {
	gl, err := gitlab.New(forge.Config{Provider: forge.ProviderGitLab, MentionHandle: "vornik"})
	require.NoError(t, err)
	recorded := func(name string) []byte {
		raw, err := os.ReadFile("gitlab/testdata/hooks/" + name + ".json")
		require.NoError(t, err)
		var hook struct{ Body json.RawMessage }
		require.NoError(t, json.Unmarshal(raw, &hook))
		return hook.Body
	}
	const repo = `"repository":{"full_name":"acme/app","default_branch":"main"}`
	events := map[string]struct {
		github string
		gitlab []byte
		is     func(forge.ForgeJob) bool
	}{
		"a request is opened": {`{"action":"opened","pull_request":{"number":1},` + repo + `}`, recorded("mr_open"),
			func(j forge.ForgeJob) bool { return j.IsChangeRequest && j.Action == "opened" }},
		"new commits": {`{"action":"synchronize","pull_request":{"number":1},` + repo + `}`, recorded("mr_update_push_oldrev_prev"),
			func(j forge.ForgeJob) bool { return j.IsChangeRequest && j.Action == "synchronize" }},
		"an issue gets a label": {`{"action":"labeled","issue":{"number":1,"labels":[{"name":"bug"}]},` + repo + `}`, recorded("issue_update_labeled"),
			func(j forge.ForgeJob) bool { return !j.IsChangeRequest && j.Action == "labeled" }},
		"a command": {`{"action":"created","issue":{"number":1,"pull_request":{}},"comment":{"body":"@vornik-companion review"},` + repo + `}`, recorded("note_mr"),
			func(j forge.ForgeJob) bool { return j.OnDemand && j.Command == "review" }},
	}
	for name, e := range events {
		for _, p := range []struct {
			provider forge.ForgeProvider
			body     []byte
		}{{&github.Provider{}, []byte(e.github)}, {gl, e.gitlab}} {
			job, ok := p.provider.ClassifyEvent(nil, p.body)
			require.True(t, ok && e.is(job), "%s on %s: %v %+v", name, p.provider.Name(), ok, job)
		}
	}
	for _, command := range []string{"full review", "pause", "resume"} {
		for _, p := range []struct {
			provider forge.ForgeProvider
			body     string
		}{{&github.Provider{}, events["a command"].github}, {gl, string(events["a command"].gitlab)}} {
			body := regexp.MustCompile(`(@vornik(?:-companion)?) review`).ReplaceAllString(p.body, "$1 "+command)
			require.NotEqual(t, p.body, body, p.provider.Name())
			job, ok := p.provider.ClassifyEvent(nil, []byte(body))
			require.True(t, ok && job.Command == command, "%s on %s: %v %+v", command, p.provider.Name(), ok, job)
		}
	}
}
