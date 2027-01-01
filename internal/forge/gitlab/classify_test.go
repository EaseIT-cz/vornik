package gitlab

// GitHub #1133 (forge-provider-design.md §10.1.1, §10.2): ClassifyEvent on
// hooks recorded from GitLab CE 19.7.0 (testdata/hooks). The neutral
// outcomes are the GitHub provider's: a labeled issue, a change request
// opened, pushed or made ready, and a comment command.

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"testing"

	"vornik.io/vornik/internal/forge"
)

const (
	headFirst  = "6319ae3db8fb0e2bd24d1aae064f698ba2ac2609"
	headSecond = "81b82e2bc1f4e964109a66843cfb941137aff0ec"
)

func loadHook(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/hooks/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Body json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f.Body
}

func testProvider(t *testing.T) *Provider {
	t.Helper()
	p, err := New(forge.Config{Provider: forge.ProviderGitLab, MentionHandle: "vornik",
		GitLab: forge.GitLabConfig{BaseURL: "https://gitlab.example.org", TokenEnv: "GITLAB_TOKEN"}})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestClassifyEvent_RecordedHooks_1133(t *testing.T) {
	p := testProvider(t)
	cr := func(action, head string) *forge.ForgeJob {
		return &forge.ForgeJob{Provider: "gitlab", Repo: "acme/team/app", Action: action, Number: 1,
			DefaultBranch: "main", IsChangeRequest: true, HeadRef: "refs/merge-requests/1/head",
			HeadSHA: head, Title: "Add feature", Body: "desc"}
	}
	for name, want := range map[string]*forge.ForgeJob{
		"mr_open":                    cr("opened", headFirst),
		"mr_update_push_oldrev_prev": cr("synchronize", headSecond),
		"mr_update_push_oldrev_base": cr("synchronize", headSecond),
		"mr_update_ready":            cr("ready_for_review", headSecond),
		"mr_update_to_draft":         nil, // entering draft asks for nothing
		"mr_update_no_change":        nil,
		"mr_close":                   nil,
		"mr_update_after_close":      nil,
		"issue_open":                 nil, // like GitHub: only a label asks for work
		"issue_update_labeled": {Provider: "gitlab", Repo: "acme/team/app", Action: "labeled", Number: 1,
			DefaultBranch: "main", Labels: []string{"vornik"}, Title: "Bug in a", Body: "steps"},
		"note_mr": {Provider: "gitlab", Repo: "acme/team/app", Action: "comment_command", Number: 1,
			DefaultBranch: "main", IsChangeRequest: true, OnDemand: true, Command: "review",
			HeadRef: "refs/merge-requests/1/head", HeadSHA: headSecond, Title: "Add feature",
			CommentBody: "@vornik review", CommentAuthor: "root", AuthorID: 1},
		"note_mr_by_project_bot": nil, // not a command
		"note_issue":             nil,
		"pipeline_pending":       nil, // pre-terminal; terminal ones are #1135's (ci_1135_test.go)
		"issue_open_signed":      nil,
	} {
		got, ok := p.ClassifyEvent(http.Header{}, loadHook(t, name))
		if want == nil {
			if ok {
				t.Errorf("%s: classified as %+v, want ignored", name, got)
			}
			continue
		}
		if !ok || !reflect.DeepEqual(got, *want) {
			t.Errorf("%s:\n got %+v (ok %v)\nwant %+v", name, got, ok, *want)
		}
	}
}

// A comment command is untrusted until #1134's AuthorChecker lands (§10.1.2:
// the fail-closed window), and a project access token's bot is recognised
// by its username offline.
func TestClassifyEvent_CommentAuthor_1133(t *testing.T) {
	p := testProvider(t)
	job, ok := p.ClassifyEvent(http.Header{}, loadHook(t, "note_mr"))
	if !ok || job.AuthorIsTrusted || job.AuthorIsBot {
		t.Fatalf("a person's command: ok %v trusted %v bot %v, want ok, untrusted, not bot", ok, job.AuthorIsTrusted, job.AuthorIsBot)
	}
	var body map[string]any
	_ = json.Unmarshal(loadHook(t, "note_mr_by_project_bot"), &body)
	body["object_attributes"].(map[string]any)["note"] = "@vornik review"
	b, _ := json.Marshal(body)
	job, ok = p.ClassifyEvent(http.Header{}, b)
	if !ok || !job.AuthorIsBot {
		t.Fatalf("a project bot's command must carry AuthorIsBot: ok %v job %+v", ok, job)
	}
}

func TestClassifyEvent_Malformed_1133(t *testing.T) {
	p := testProvider(t)
	for _, b := range []string{``, `{}`, `not json`, `{"object_kind":"merge_request"}`, `{"object_kind":"merge_request","project":{"path_with_namespace":"a/b"},"object_attributes":{"action":"open"}}`} {
		if job, ok := p.ClassifyEvent(http.Header{}, []byte(b)); ok {
			t.Errorf("%q classified as %+v", b, job)
		}
	}
}

// GitHub #1137: GitLab sends only open for an issue created with a label. It
// starts work where the operator asked for it, and nowhere else.
func TestClassifyEvent_AnIssueOpenedWithALabel1137(t *testing.T) {
	body := func(action, labels string) []byte {
		return []byte(`{"object_kind":"issue","project":{"path_with_namespace":"acme/team/app","default_branch":"main"},
"user":{"id":7,"username":"ann"},"object_attributes":{"iid":1,"action":"` + action + `","title":"T","description":"D"},"labels":` + labels + `}`)
	}
	p := testProvider(t)
	_, ok := p.ClassifyEvent(nil, body("open", `[{"title":"bug"}]`))
	if ok {
		t.Error("an existing configuration starts more work than before")
	}
	p.labelsOnOpen = true
	job, ok := p.ClassifyEvent(nil, body("open", `[{"title":"bug"}]`))
	if !job.NeedsTrustedAuthor || job.AuthorID != 7 {
		t.Errorf("a guest can set a label while creating an issue, so its author must be checked: %+v", job)
	}
	if !ok || job.Action != "labeled" || job.Number != 1 || len(job.Labels) != 1 || job.Labels[0] != "bug" {
		t.Errorf("%v %+v", ok, job)
	}
	for _, other := range [][]byte{body("open", `[]`), body("close", `[{"title":"bug"}]`), body("update", `[{"title":"bug"}]`)} {
		if job, ok := p.ClassifyEvent(nil, other); ok {
			t.Errorf("started by %s: %+v", other, job)
		}
	}
}
