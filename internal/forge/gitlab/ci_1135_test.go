package gitlab

// GitHub #1135 (forge-provider-design.md §10.4a): pipeline hooks recorded
// from GitLab CE 19.7.0 with a project runner (testdata/ci).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"vornik.io/vornik/internal/forge"
)

const ciSHA = "1d724a42566f9c62d95d48298871504aa0b18de3"

func loadCIHook(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/ci/hooks/" + name + ".json")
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

func TestClassifyEvent_Pipelines_1135(t *testing.T) {
	p := testProvider(t)
	ci := func(runID int64, conclusion, source string) *forge.CIRef {
		return &forge.CIRef{RunID: runID, HeadSHA: ciSHA, Conclusion: conclusion,
			WorkflowName: ".gitlab-ci.yml (" + source + ")", WorkflowPath: ".gitlab-ci.yml"}
	}
	for name, want := range map[string]*forge.ForgeJob{
		"pipeline_success_mr": {Provider: "gitlab", Repo: "root/ci", Action: "completed", DefaultBranch: "main",
			Number: 1, HeadRef: "refs/merge-requests/1/head", HeadSHA: ciSHA, CI: ci(2, "success", "merge_request_event")},
		"pipeline_failed_api": {Provider: "gitlab", Repo: "root/ci", Action: "completed", DefaultBranch: "main",
			HeadSHA: ciSHA, CI: ci(1, "failure", "api")},
		"pipeline_canceled": {Provider: "gitlab", Repo: "root/ci", Action: "completed", DefaultBranch: "main",
			HeadSHA: ciSHA, CI: ci(3, "cancelled", "api")},
		// Pre-terminal statuses, including a late running after canceled.
		"pipeline_pending_mr":             nil,
		"pipeline_canceling":              nil,
		"pipeline_running_after_canceled": nil,
	} {
		got, ok := p.ClassifyEvent(http.Header{}, loadCIHook(t, name))
		if want == nil {
			if ok {
				t.Errorf("%s: classified %+v, want ignored", name, got)
			}
			continue
		}
		if !ok || !reflect.DeepEqual(got, *want) {
			t.Errorf("%s:\n got %+v ci %+v (ok %v)\nwant %+v ci %+v", name, got, got.CI, ok, *want, want.CI)
		}
	}
}

// The hook's variables and the pipeline's name can carry a value a trigger
// passed; neither reaches the job.
func TestClassifyEvent_PipelineCarriesNoVariables_1135(t *testing.T) {
	var body map[string]any
	_ = json.Unmarshal(loadCIHook(t, "pipeline_failed_api"), &body)
	oa := body["object_attributes"].(map[string]any)
	oa["name"] = "deploy with secret-value-123"
	oa["variables"] = []any{map[string]any{"key": "TOKEN", "value": "secret-value-123"}}
	b, _ := json.Marshal(body)
	job, ok := testProvider(t).ClassifyEvent(http.Header{}, b)
	raw, _ := json.Marshal(job)
	if !ok || strings.Contains(string(raw), "secret-value-123") {
		t.Fatalf("a pipeline variable or name reached the job: %s", raw)
	}
}

func ciFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/ci/api/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const ciProj = "/api/v4/projects/root%2Fci"

func TestFetchCIRun_MergeRequestPipeline_1135(t *testing.T) {
	p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + ciProj + "/pipelines/2":      answer(200, ciFixture(t, "pipeline_success.json")),
		"GET " + ciProj + "/pipelines/2/jobs": answer(200, ciFixture(t, "pipeline_jobs.json")),
	})
	run, err := p.FetchCIRun(context.Background(), "root/ci", 2)
	if err != nil {
		t.Fatal(err)
	}
	if run.RunID != 2 || run.HeadSHA != ciSHA || run.Conclusion != "success" || run.Number != 1 ||
		run.WorkflowPath != ".gitlab-ci.yml" || run.WorkflowName != ".gitlab-ci.yml (merge_request_event)" ||
		run.StartedAt.IsZero() || run.CompletedAt.IsZero() || len(run.Jobs) != 2 {
		t.Fatalf("run %+v", run)
	}
	// Constructed from the configured host, never the API's web_url
	// (http://127.0.0.1:8929/... in the fixture).
	if run.URL != "https://gitlab.example.org/root/ci/-/pipelines/2" {
		t.Errorf("URL %q", run.URL)
	}
	for _, j := range run.Jobs {
		if j.Status != "completed" || j.Conclusion != "success" {
			t.Errorf("job %+v", j)
		}
	}
}

func TestFetchCIRun_BranchPipelineFindsItsMergeRequest_1135(t *testing.T) {
	branch := func(t *testing.T, mrs string) forge.CIRun {
		p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
			"GET " + ciProj + "/pipelines/1":                                     answer(200, ciFixture(t, "pipeline_failed.json")),
			"GET " + ciProj + "/pipelines/1/jobs":                                answer(200, ciFixture(t, "pipeline_jobs_failed.json")),
			"GET " + ciProj + "/repository/commits/" + ciSHA + "/merge_requests": answer(200, []byte(mrs)),
		})
		run, err := p.FetchCIRun(context.Background(), "root/ci", 1)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	if run := branch(t, string(ciFixture(t, "commit_merge_requests.json"))); run.Number != 1 || run.Conclusion != "failure" {
		t.Fatalf("one open merge request at the head: %+v", run)
	}
	two := `[{"iid":1,"state":"opened","sha":"` + ciSHA + `"},{"iid":2,"state":"opened","sha":"` + ciSHA + `"}]`
	if run := branch(t, two); run.Number != 0 {
		t.Errorf("two candidates must not be guessed between: Number %d", run.Number)
	}
	for name, mrs := range map[string]string{
		"closed":   `[{"iid":1,"state":"closed","sha":"` + ciSHA + `"}]`,
		"moved on": `[{"iid":1,"state":"opened","sha":"0000000000000000000000000000000000000000"}]`,
		"none":     `[]`,
	} {
		if run := branch(t, mrs); run.Number != 0 {
			t.Errorf("%s: Number %d, want 0", name, run.Number)
		}
	}
}

func TestFetchCIRun_RunningAgainIsNotFinished_1135(t *testing.T) {
	var pl map[string]any
	_ = json.Unmarshal(ciFixture(t, "pipeline_failed.json"), &pl)
	pl["status"] = "running"
	b, _ := json.Marshal(pl)
	p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + ciProj + "/pipelines/1": answer(200, b),
	})
	if _, err := p.FetchCIRun(context.Background(), "root/ci", 1); !errors.Is(err, forge.ErrCIRunNotFinished) {
		t.Fatalf("err %v, want ErrCIRunNotFinished", err)
	}
}

func TestCIArtifacts_1135(t *testing.T) {
	zip := ciFixture(t, "job_sarif_artifacts.zip")
	p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + ciProj + "/pipelines/2/jobs": answer(200, ciFixture(t, "pipeline_jobs.json")),
		"GET " + ciProj + "/jobs/5/artifacts": answer(200, zip),
		"GET " + ciProj + "/jobs/4/artifacts": answer(404, ciFixture(t, "job_artifacts_missing.json")),
	})
	arts, err := p.ListCIArtifacts(context.Background(), "root/ci", 2)
	if err != nil || len(arts) != 1 || arts[0] != (forge.CIArtifact{ID: 5, Name: "sarif", SizeBytes: 192}) {
		t.Fatalf("artifacts %+v %v", arts, err)
	}
	got, err := p.FetchCIArtifact(context.Background(), "root/ci", 5, 1<<20)
	if err != nil || string(got) != string(zip) {
		t.Fatalf("download: %d bytes, %v", len(got), err)
	}
	if _, err := p.FetchCIArtifact(context.Background(), "root/ci", 5, 100); !errors.Is(err, forge.ErrCIArtifactTooLarge) {
		t.Fatalf("over the cap: %v, want ErrCIArtifactTooLarge", err)
	}
	if _, err := p.FetchCIArtifact(context.Background(), "root/ci", 4, 1<<20); err == nil {
		t.Fatal("a job without an archive must be an error")
	}
	for _, c := range f.calls {
		if c.Token != "glpat-test" {
			t.Errorf("%s %s without the token", c.Method, c.RawPath)
		}
	}
}

// An instance with object storage redirects the download. PRIVATE-TOKEN is a
// custom header Go would carry to the storage host, so the redirect is
// followed by hand, once, over https, without it.
func TestFetchCIArtifact_RedirectDropsTheToken_1135(t *testing.T) {
	var storageSawToken, storageCalled bool
	storage := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		storageCalled = true
		storageSawToken = r.Header.Get("PRIVATE-TOKEN") != ""
		_, _ = w.Write([]byte("zipbytes"))
	}))
	defer storage.Close()
	p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + ciProj + "/jobs/5/artifacts": answer(302, nil, "Location", storage.URL+"/signed?x=1"),
	})
	p.httpClient = storage.Client()
	p.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	got, err := p.FetchCIArtifact(context.Background(), "root/ci", 5, 1<<20)
	if err != nil || string(got) != "zipbytes" || !storageCalled || storageSawToken {
		t.Fatalf("redirect: %q %v called %v token %v", got, err, storageCalled, storageSawToken)
	}
}

func TestFetchCIArtifact_RefusesAPlainHTTPRedirect_1135(t *testing.T) {
	p, _ := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET " + ciProj + "/jobs/5/artifacts": answer(302, nil, "Location", "http://storage.example/x"),
	})
	if _, err := p.FetchCIArtifact(context.Background(), "root/ci", 5, 1<<20); err == nil {
		t.Fatal("a redirect to plain http must be refused")
	}
}

// §10.4a step 4: Vornik's status as a GitLab commit status. GitLab has no
// neutral state and refuses descriptions over 255 characters (measured).
func TestCreateCheckRun_1135(t *testing.T) {
	for name, c := range map[string]struct {
		conclusion, title, state, desc string
	}{
		"success": {"success", "No blockers", "success", "No blockers"},
		"failure": {"failure", "2 blockers", "failed", "2 blockers"},
		"neutral": {"neutral", "3 findings", "success", "Informational: 3 findings"},
		"long":    {"neutral", strings.Repeat("é", 300), "success", "Informational: " + strings.Repeat("é", 240)},
	} {
		p, f := newFake(t, map[string]func(http.ResponseWriter, *http.Request){
			"POST " + ciProj + "/statuses/" + ciSHA: answer(201, ciFixture(t, "status_success.json")),
		})
		err := p.CreateCheckRun(context.Background(), "root/ci", forge.CheckRunSpec{Name: "Vornik review", HeadSHA: ciSHA, Conclusion: c.conclusion, Title: c.title})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var sent map[string]string
		_ = json.Unmarshal([]byte(f.calls[0].Body), &sent)
		if sent["state"] != c.state || sent["description"] != c.desc || sent["name"] != "Vornik review" {
			t.Errorf("%s: sent %v", name, sent)
		}
		if n := len([]rune(sent["description"])); n > 255 {
			t.Errorf("%s: description %d characters", name, n)
		}
	}
	p, f := newFake(t, nil)
	if err := p.CreateCheckRun(context.Background(), "root/ci", forge.CheckRunSpec{Name: "x", HeadSHA: ciSHA, Conclusion: "action_required"}); err == nil || len(f.calls) != 0 {
		t.Fatalf("an unmapped conclusion must be refused before any request: %v, %d calls", err, len(f.calls))
	}
	p, _ = newFake(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST " + ciProj + "/statuses/" + ciSHA: answer(400, ciFixture(t, "status_neutral_refused.json")),
	})
	if err := p.CreateCheckRun(context.Background(), "root/ci", forge.CheckRunSpec{Name: "x", HeadSHA: ciSHA, Conclusion: "success"}); err == nil {
		t.Fatal("a refused status must be an error")
	}
}
