//go:build e2e_http || e2e_ui

package testbed

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/testutil/testenv"
)

// The one repository of the stand-in GitHub, its default branch, and the name
// of the webhook source that GitHub.Project configures.
const (
	ForgeRepo     = "acme/bikes"
	ForgeBranch   = "main"
	WebhookSource = "github"

	forgeToken  = "ghs_e2e_installation_token"
	forgeSecret = "e2e-webhook-secret"
	firstPull   = 41 // the number of the first pull request
)

// GitHub stands in for a GitHub Enterprise server with one repository and one
// installed App. The repository is a bare one on disk that git's own HTTP
// program serves, so a clone, a fetch and a push are real; the API answers the
// calls the daemon makes and keeps what they wrote. It is stricter than kind:
// a push or a call without the installation's token is refused, a second open
// pull request for a branch is refused, and so is an App's approval of its own
// pull request, as GitHub does. Every request that would merge, close or mark
// something ready is refused and listed (Forbidden), and so is every call it
// does not know (Unknown).
type GitHub struct {
	URL string   // https://127.0.0.1:<port>
	Env []string // what the daemon needs to trust it (Options.Env)

	dir    string // the App's key and git/acme/bikes.git
	server *httptest.Server
	t      testing.TB

	mu        sync.Mutex
	issues    []*ForgeIssue
	pulls     []*PullRequest
	checks    map[string][]map[string]any // by commit
	requests  []string                    // "METHOD /path", in order
	forbidden []string
	unknown   []string
	faults    []*ForgeFault
}

// ForgeIssue is an issue of the repository.
type ForgeIssue struct {
	Number      int
	Title, Body string
	Labels      []string
	Assignee    string // "" is nobody
}

// PullRequest is what was opened, and what was written on it since.
type PullRequest struct {
	Number                  int
	Title, Body, Head, Base string
	Draft                   bool
	Labels                  []string
	Reviews, Comments       []ForgeNote
}

// ForgeNote is a review or a comment.
type ForgeNote struct {
	Body  string
	Event string // of a review: APPROVE, REQUEST_CHANGES or COMMENT
	At    time.Time
	App   bool // the daemon wrote it
}

// ForgeFault changes how the stand-in answers the requests that contain On
// ("POST /repos/acme/bikes/pulls"; the query counts).
type ForgeFault struct {
	On     string
	Times  int // how many requests; 0 is each of them
	Status int // the answer; 0 is the usual one
	Header map[string]string
	// Hold keeps the answer until the daemon is gone. The request is done
	// first when Status is 0 and Done is set: only its answer is lost.
	Hold, Done bool

	arrived chan struct{}
	seen    int
}

// NewGitHub starts one for a test. files are the content of its first commit.
func NewGitHub(t testing.TB, files map[string]string) *GitHub {
	t.Helper()
	g := &GitHub{t: t, dir: t.TempDir(), checks: map[string][]map[string]any{}}
	cert, authority := certificate(t, "127.0.0.1")
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(g.dir, "authority.pem")
	for name, b := range map[string][]byte{ca: authority,
		g.keyFile(): pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})} {
		if err := os.WriteFile(name, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g.server = httptest.NewUnstartedServer(http.HandlerFunc(g.serve))
	g.server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}} //nolint:gosec // a stand-in on loopback
	g.server.StartTLS()
	t.Cleanup(func() { g.server.CloseClientConnections(); g.server.Close() })
	g.URL = g.server.URL
	g.Env = []string{"SSL_CERT_FILE=" + ca, "GIT_SSL_CAINFO=" + ca}

	work := filepath.Join(g.dir, "first")
	g.git("", "init", "-q", "--bare", "-b", ForgeBranch, g.bare())
	g.git("", "init", "-q", "-b", ForgeBranch, work)
	for name, body := range files {
		p := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g.git(work, "add", ".")
	g.git(work, "commit", "-q", "-m", "The shop's first commit")
	g.git(work, "push", "-q", g.bare(), ForgeBranch)
	return g
}

func (g *GitHub) keyFile() string { return filepath.Join(g.dir, "app.pem") }
func (g *GitHub) bare() string    { return filepath.Join(g.dir, "git", ForgeRepo+".git") }

// git runs git on this side of the network, as nobody's configuration says.
func (g *GitHub) git(dir string, args ...string) string {
	g.t.Helper()
	out, err := g.tryGit(dir, args...)
	if err != nil {
		g.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func (g *GitHub) tryGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = testenv.Clean("GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_SSL_CAINFO="+filepath.Join(g.dir, "authority.pem"),
		"GIT_AUTHOR_NAME=Example", "GIT_AUTHOR_EMAIL=example@example.invalid",
		"GIT_COMMITTER_NAME=Example", "GIT_COMMITTER_EMAIL=example@example.invalid")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Project is the part of a project's file that connects it to the stand-in:
// its forge, and a webhook source for issues and pull requests.
func (g *GitHub) Project(issueWorkflow, reviewWorkflow string) string {
	return fmt.Sprintf(`forge:
  provider: github
  review_draft_prs: true
  github:
    app_id: 1
    installation_id: 2
    private_key_path: %q
    api_base_url: %q
    repo: %q
  issues:
    repos: [%q]
    open_change_requests: true
webhooks:
  sources:
    - name: %q
      secret: %q
      repos: [%q]
      require_forge_event: true
      task_type_template: "forge-event"
      workflow_id: %q
      change_request_workflow_id: %q
`, g.keyFile(), g.URL+"/api/v3", ForgeRepo, ForgeRepo, WebhookSource, forgeSecret, ForgeRepo, issueWorkflow, reviewWorkflow)
}

// Clone makes the project's folder a clone of the repository, as an operator
// does before the first task.
func (g *GitHub) Clone(w *World, project string) {
	g.t.Helper()
	to := filepath.Join(w.Dir, "workspaces", project)
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		g.t.Fatal(err)
	}
	g.git("", "clone", "-q", g.URL+"/"+ForgeRepo+".git", to)
}

// AddIssue opens an issue.
func (g *GitHub) AddIssue(i ForgeIssue) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.issues = append(g.issues, &i)
}

// Labeled is the event GitHub sends when somebody labels the issue.
func (g *GitHub) Labeled(number int) (event string, payload map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return "issues", map[string]any{"action": "labeled", "repository": repository(), "issue": g.issue(number).json()}
}

// Pull is the event GitHub sends for a pull request: "opened", or
// "synchronize" after a push to its branch.
func (g *GitHub) Pull(action string, number int) (event string, payload map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return "pull_request", map[string]any{"action": action, "number": number, "repository": repository(), "pull_request": g.pullJSON(g.pull(number))}
}

// Deliver sends an event to the daemon's webhook as GitHub does, signed with
// the source's secret, and returns the answer. A repeated delivery has the
// same id.
func (g *GitHub) Deliver(w *World, project, id, event string, payload map[string]any) (status int, body string) {
	return g.deliver(w, project, id, event, forgeSecret, payload)
}

// DeliverForged is Deliver by somebody who does not know the secret.
func (g *GitHub) DeliverForged(w *World, project, id, event string, payload map[string]any) (status int, body string) {
	return g.deliver(w, project, id, event, "a guess", payload)
}

func (g *GitHub) deliver(w *World, project, id, event, secret string, payload map[string]any) (int, string) {
	g.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		g.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(raw)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, w.URL+"/api/v1/webhooks/"+project+"/"+WebhookSource, bytes.NewReader(raw))
	if err != nil {
		g.t.Fatal(err)
	}
	for k, v := range map[string]string{"Content-Type": "application/json", "X-GitHub-Event": event, "X-GitHub-Delivery": id,
		"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil))} {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatal(err)
	}
	return resp.StatusCode, string(answer)
}

// Fault adds one, before those that are there. The channel closes when the
// first request it is for has arrived.
func (g *GitHub) Fault(f ForgeFault) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	f.arrived = make(chan struct{})
	g.faults = append([]*ForgeFault{&f}, g.faults...)
	return f.arrived
}

// Comment is a person with write access commenting on a pull request.
func (g *GitHub) Comment(number int, text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pr := g.pull(number)
	pr.Comments = append(pr.Comments, ForgeNote{Body: text, At: time.Now()})
}

// FailCheck gives the pull request's last commit a failed CI job.
func (g *GitHub) FailCheck(number int, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	sha := g.head(g.pull(number).Head)
	g.checks[sha] = append(g.checks[sha], map[string]any{"id": 900 + len(g.checks[sha]), "name": name, "status": "completed", "conclusion": "failure",
		"started_at": "2026-12-25T00:00:00Z", "completed_at": "2026-12-25T00:01:00Z",
		"check_suite": map[string]any{"id": 1}, "app": map[string]any{"slug": "github-actions"}})
}

// ForgeJobLog is the end of the log of every failed CI job.
const ForgeJobLog = "--- FAIL: TestTheBellRings"

// Pulls are the pull requests as they are now.
func (g *GitHub) Pulls() (out []PullRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, pr := range g.pulls {
		c := *pr
		c.Labels = append([]string(nil), pr.Labels...)
		c.Reviews, c.Comments = append([]ForgeNote(nil), pr.Reviews...), append([]ForgeNote(nil), pr.Comments...)
		out = append(out, c)
	}
	return out
}

// Head is the commit a branch of the remote points at, "" when there is none.
func (g *GitHub) Head(branch string) string { return g.head(branch) }

func (g *GitHub) head(branch string) string {
	out, err := g.tryGit(g.bare(), "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	if err != nil {
		return ""
	}
	return out
}

// Branches are the remote's branches.
func (g *GitHub) Branches() []string {
	g.t.Helper()
	return strings.Fields(g.git(g.bare(), "for-each-ref", "--format=%(refname:short)", "refs/heads"))
}

// Commits is how many commits, merges aside, a branch has beyond the default
// branch.
func (g *GitHub) Commits(branch string) int {
	g.t.Helper()
	n, _ := strconv.Atoi(g.git(g.bare(), "rev-list", "--count", "--no-merges", ForgeBranch+".."+branch))
	return n
}

// Show is a file as it is on a branch of the remote.
func (g *GitHub) Show(branch, file string) string {
	g.t.Helper()
	return g.git(g.bare(), "show", branch+":"+file)
}

// Requests counts the requests that contained part, as in ForgeFault.On.
func (g *GitHub) Requests(part string) (n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, r := range g.requests {
		if strings.Contains(r, part) {
			n++
		}
	}
	return n
}

// Forbidden lists what the daemon tried and must never do: merge, mark ready,
// close, push to the default branch, delete a branch. (A forced push goes
// through, as on GitHub: a test sees it by Head.)
func (g *GitHub) Forbidden() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.forbidden...)
}

// Unknown lists calls the stand-in has no answer for.
func (g *GitHub) Unknown() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.unknown...)
}

func repository() map[string]any {
	return map[string]any{"full_name": ForgeRepo, "default_branch": ForgeBranch}
}

func labels(names []string) []map[string]any {
	out := []map[string]any{}
	for _, n := range names {
		out = append(out, map[string]any{"name": n})
	}
	return out
}

func (i *ForgeIssue) json() map[string]any {
	assignees := []map[string]any{}
	if i.Assignee != "" {
		assignees = append(assignees, map[string]any{"login": i.Assignee})
	}
	return map[string]any{"number": i.Number, "title": i.Title, "body": i.Body, "state": "open", "user": map[string]any{"login": "a-customer"},
		"labels": labels(i.Labels), "assignees": assignees, "created_at": "2026-12-20T08:00:00Z", "updated_at": "2026-12-20T08:00:00Z", "comments": 0}
}

func (g *GitHub) issue(number int) *ForgeIssue {
	for _, i := range g.issues {
		if i.Number == number {
			return i
		}
	}
	return nil
}

func (g *GitHub) pull(number int) *PullRequest {
	if i := number - firstPull; i >= 0 && i < len(g.pulls) {
		return g.pulls[i]
	}
	return nil
}

func (g *GitHub) pullJSON(pr *PullRequest) map[string]any {
	return map[string]any{"number": pr.Number, "html_url": fmt.Sprintf("%s/%s/pull/%d", g.URL, ForgeRepo, pr.Number), "state": "open", "draft": pr.Draft,
		"title": pr.Title, "body": pr.Body, "labels": labels(pr.Labels), "user": map[string]any{"login": "vornik-e2e[bot]"},
		"head": map[string]any{"ref": pr.Head, "sha": g.head(pr.Head), "repo": repository()}, "base": map[string]any{"ref": pr.Base}}
}

func (g *GitHub) serve(w http.ResponseWriter, r *http.Request) {
	at := r.Method + " " + strings.TrimPrefix(r.URL.Path, "/api/v3")
	if r.URL.RawQuery != "" {
		at += "?" + r.URL.RawQuery
	}
	g.mu.Lock()
	g.requests = append(g.requests, at)
	fault := g.fault(at)
	g.mu.Unlock()
	body, err := io.ReadAll(r.Body) // read whole, or a held request does not notice that the daemon is gone
	if err != nil {
		return
	}
	r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
	if fault != nil {
		if fault.Hold {
			if fault.Done {
				g.answer(httptest.NewRecorder(), r)
			}
			close(fault.arrived)
			<-r.Context().Done() // the daemon is gone, or the test has ended
			return
		}
		if fault.Status != 0 {
			for k, v := range fault.Header {
				w.Header().Set(k, v)
			}
			reply(w, fault.Status, map[string]any{"message": "a fault of the stand-in"})
			return
		}
	}
	g.answer(w, r)
}

func (g *GitHub) fault(at string) *ForgeFault {
	for _, f := range g.faults {
		if strings.Contains(at, f.On) && (f.Times == 0 || f.seen < f.Times) {
			f.seen++
			if f.Hold { // one answer is held; the next daemon gets its own
				f.Times = 1
			} else if f.seen == 1 {
				close(f.arrived)
			}
			return f
		}
	}
	return nil
}

func (g *GitHub) answer(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/"+ForgeRepo+".git/") {
		g.serveGit(w, r)
		return
	}
	g.serveAPI(w, r)
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// serveGit is git over HTTP: anybody reads, the installation's token writes.
func (g *GitHub) serveGit(w http.ResponseWriter, r *http.Request) {
	user, password, _ := r.BasicAuth()
	env := []string{"GIT_PROJECT_ROOT=" + filepath.Join(g.dir, "git"), "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	if strings.HasSuffix(r.URL.Path, "/git-receive-pack") || r.URL.Query().Get("service") == "git-receive-pack" {
		if user != "x-access-token" || password != forgeToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="stand-in"`)
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		env = append(env, "REMOTE_USER="+user) // git's program lets only a named user push
	}
	if strings.HasSuffix(r.URL.Path, "/git-receive-pack") && !g.allowPush(w, r) {
		return
	}
	backend, err := exec.LookPath("git-http-backend")
	if err != nil {
		backend = filepath.Join(gitExecPath(), "git-http-backend")
	}
	(&cgi.Handler{Path: backend, Env: env, Stderr: io.Discard}).ServeHTTP(w, r)
}

var gitExecPath = sync.OnceValue(func() string {
	out, _ := exec.Command("git", "--exec-path").Output()
	return strings.TrimSpace(string(out))
})

// pushLine is one ref a push changes: old commit, new commit, name.
var pushLine = regexp.MustCompile(`([0-9a-f]{40}) ([0-9a-f]{40}) refs/heads/([^\x00\n ]+)`)

// allowPush lets a push through that adds commits to a branch of its own.
func (g *GitHub) allowPush(w http.ResponseWriter, r *http.Request) bool {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	for _, m := range pushLine.FindAllSubmatch(body, -1) {
		if branch := string(m[3]); branch == ForgeBranch || strings.Trim(string(m[2]), "0") == "" {
			g.mu.Lock()
			g.forbidden = append(g.forbidden, "push to "+branch)
			g.mu.Unlock()
			http.Error(w, "refused", http.StatusForbidden)
			return false
		}
	}
	return true
}

var (
	issueAt = regexp.MustCompile(`^/repos/` + ForgeRepo + `/issues/(\d+)(/comments|/labels)?$`)
	pullAt  = regexp.MustCompile(`^/repos/` + ForgeRepo + `/pulls/(\d+)(/reviews)?$`)
	diffAt  = regexp.MustCompile(`^/repos/` + ForgeRepo + `/compare/([0-9a-f]+)\.\.\.([0-9a-f]+)$`)
	checkAt = regexp.MustCompile(`^/repos/` + ForgeRepo + `/commits/([0-9a-f]+)/check-runs$`)
	jobAt   = regexp.MustCompile(`^/repos/` + ForgeRepo + `/actions/jobs/\d+/logs$`)
)

func (g *GitHub) serveAPI(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v3")
	raw, _ := io.ReadAll(r.Body)
	g.mu.Lock()
	defer g.mu.Unlock()
	granted := map[string]string{"metadata": "read", "contents": "write", "issues": "write", "pull_requests": "write", "checks": "write", "actions": "read"}
	switch { // calls that carry the App's own signature, or none
	case r.Method == "POST" && path == "/app/installations/2/access_tokens":
		reply(w, 201, map[string]any{"token": forgeToken, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": granted})
		return
	case r.Method == "GET" && path == "/app/installations/2":
		reply(w, 200, map[string]any{"id": 2, "permissions": granted})
		return
	case r.Method == "GET" && path == "/joblog":
		if r.Header.Get("Authorization") != "" {
			g.forbidden = append(g.forbidden, "the token was sent to the address of a log")
		}
		_, _ = io.WriteString(w, "2026-12-25T00:00:00.0000000Z "+ForgeJobLog+"\n2026-12-25T00:00:01.0000000Z ##[error]Process completed with exit code 1.\n")
		return
	}
	if auth := r.Header.Get("Authorization"); auth != "token "+forgeToken && auth != "Bearer "+forgeToken {
		g.unknown = append(g.unknown, "without the token: "+r.Method+" "+path)
		reply(w, 401, map[string]any{"message": "Bad credentials"})
		return
	}
	var in struct {
		Title, Head, Base, Body, Event, Query string
		Draft                                 *bool
		Labels                                []string
		State                                 string
	}
	_ = json.Unmarshal(raw, &in)
	number := func(m []string) int { n, _ := strconv.Atoi(m[1]); return n }
	refuse := func() {
		g.forbidden = append(g.forbidden, r.Method+" "+path+" "+string(raw))
		reply(w, 403, map[string]any{"message": "refused by the stand-in"})
	}
	diff := strings.Contains(r.Header.Get("Accept"), "diff")
	switch m := pullAt.FindStringSubmatch(path); {
	case r.Method == "GET" && path == "/repos/"+ForgeRepo:
		reply(w, 200, repository())
	case r.Method == "GET" && path == "/repos/"+ForgeRepo+"/issues":
		list := []map[string]any{}
		for _, i := range g.issues {
			list = append(list, i.json())
		}
		reply(w, 200, list)
	case r.Method == "GET" && path == "/repos/"+ForgeRepo+"/pulls":
		list := []map[string]any{}
		for _, pr := range g.pulls {
			if q := r.URL.Query(); q.Get("head") == "acme:"+pr.Head && q.Get("base") == pr.Base {
				list = append(list, g.pullJSON(pr))
			}
		}
		reply(w, 200, list)
	case r.Method == "POST" && path == "/repos/"+ForgeRepo+"/pulls":
		for _, pr := range g.pulls {
			if pr.Head == in.Head && pr.Base == in.Base {
				reply(w, 422, map[string]any{"message": "A pull request already exists for acme:" + in.Head + "."})
				return
			}
		}
		if g.head(in.Head) == "" {
			reply(w, 422, map[string]any{"message": "Validation Failed: head"})
			return
		}
		pr := &PullRequest{Number: firstPull + len(g.pulls), Title: in.Title, Body: in.Body, Head: in.Head, Base: in.Base, Draft: in.Draft != nil && *in.Draft}
		g.pulls = append(g.pulls, pr)
		g.followPulls()
		reply(w, 201, g.pullJSON(pr))
	case m != nil && g.pull(number(m)) != nil && m[2] == "" && r.Method == "GET":
		pr := g.pull(number(m))
		if diff {
			g.writeDiff(w, pr.Base+"..."+pr.Head)
			return
		}
		reply(w, 200, g.pullJSON(pr))
	case m != nil && g.pull(number(m)) != nil && m[2] != "" && r.Method == "POST":
		if in.Event != "COMMENT" { // the App opened it
			reply(w, 422, map[string]any{"message": "Unprocessable Entity", "errors": []string{"Can not approve your own pull request"}})
			return
		}
		pr := g.pull(number(m))
		pr.Reviews = append(pr.Reviews, ForgeNote{Body: in.Body, Event: in.Event, At: time.Now(), App: true})
		reply(w, 200, map[string]any{"id": len(pr.Reviews)})
	case strings.HasPrefix(path, "/repos/"+ForgeRepo+"/pulls/"), r.Method == "DELETE", r.Method == "PATCH", strings.HasSuffix(path, "/merges"):
		refuse()
	case r.URL.Path == "/api/graphql":
		if strings.HasPrefix(strings.TrimSpace(in.Query), "mutation") {
			refuse()
			return
		}
		g.writeNotes(w, raw)
	case r.Method == "GET" && diffAt.MatchString(path):
		c := diffAt.FindStringSubmatch(path)
		g.writeDiff(w, c[1]+"..."+c[2])
	case r.Method == "GET" && checkAt.MatchString(path):
		runs := g.checks[checkAt.FindStringSubmatch(path)[1]]
		if runs == nil {
			runs = []map[string]any{}
		}
		reply(w, 200, map[string]any{"total_count": len(runs), "check_runs": runs})
	case r.Method == "GET" && jobAt.MatchString(path):
		http.Redirect(w, r, g.URL+"/api/v3/joblog", http.StatusFound)
	default:
		g.serveIssue(w, r, path, in.Body, in.Labels)
	}
}

func (g *GitHub) serveIssue(w http.ResponseWriter, r *http.Request, path, body string, add []string) {
	if m := issueAt.FindStringSubmatch(path); m != nil {
		n, _ := strconv.Atoi(m[1])
		issue, pr := g.issue(n), g.pull(n)
		switch at := r.Method + " " + m[2]; {
		case at == "GET " && issue != nil:
			reply(w, 200, issue.json())
			return
		case at == "GET /comments" && issue != nil:
			reply(w, 200, []any{})
			return
		case at == "POST /labels" && pr != nil:
			pr.Labels = append(pr.Labels, add...)
			reply(w, 200, labels(pr.Labels))
			return
		case at == "POST /comments" && pr != nil:
			pr.Comments = append(pr.Comments, ForgeNote{Body: body, At: time.Now(), App: true})
			reply(w, 201, map[string]any{"id": len(pr.Comments)})
			return
		}
	}
	g.unknown = append(g.unknown, r.Method+" "+path)
	reply(w, 404, map[string]any{"message": "Not Found"})
}

// followPulls gives each pull request its refs/pull/<n>/head, as a symbolic
// ref, so that it follows the branch.
func (g *GitHub) followPulls() {
	for _, pr := range g.pulls {
		_, _ = g.tryGit(g.bare(), "symbolic-ref", fmt.Sprintf("refs/pull/%d/head", pr.Number), "refs/heads/"+pr.Head)
	}
}

func (g *GitHub) writeDiff(w http.ResponseWriter, span string) {
	out, err := g.tryGit(g.bare(), "diff", span)
	if err != nil {
		reply(w, 404, map[string]any{"message": "Not Found"})
		return
	}
	_, _ = io.WriteString(w, out+"\n")
}

// writeNotes answers the one query the daemon has: the notes of a pull request.
func (g *GitHub) writeNotes(w http.ResponseWriter, raw []byte) {
	var in struct {
		Variables struct{ Number int }
	}
	_ = json.Unmarshal(raw, &in)
	list := func(notes []ForgeNote) map[string]any {
		nodes := []map[string]any{}
		for _, n := range notes {
			node := map[string]any{"body": n.Body, "state": "COMMENTED", "createdAt": n.At.UTC(), "authorAssociation": "MEMBER", "viewerDidAuthor": n.App}
			if n.App {
				node["authorAssociation"] = "NONE"
			}
			nodes = append(nodes, node)
		}
		return map[string]any{"pageInfo": map[string]any{}, "nodes": nodes}
	}
	pr := g.pull(in.Variables.Number)
	if pr == nil {
		reply(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": nil}}})
		return
	}
	reply(w, 200, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
		"reviewThreads": list(nil), "reviews": list(pr.Reviews), "comments": list(pr.Comments)}}}})
}
