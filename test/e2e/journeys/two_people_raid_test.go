//go:build e2e_journeys

package journeys

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/test/e2e/testbed"
)

// caller is one way into the daemon.
type caller struct {
	name  string
	dress func(*http.Request)
}

func bearer(name, key string) caller {
	return caller{name, func(r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/git/") {
			r.SetBasicAuth("git", key)
			return
		}
		r.Header.Set("Authorization", "Bearer "+key)
	}}
}

func session(name string, cookies []*http.Cookie) caller {
	return caller{name, func(r *http.Request) {
		for _, c := range cookies {
			r.AddCookie(c)
			if c.Name == authsession.CSRFCookieName {
				r.Header.Set("X-Vornik-CSRF", c.Value)
			}
		}
	}}
}

type reply struct {
	status int
	text   string // the address it sends the browser to, and the body
}

var plain = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// ask sends one request, and again when the daemon says that they come too fast.
func (w *town) ask(t *testing.T, c caller, method, path, body string) reply {
	t.Helper()
	var got reply
	for range 30 {
		if got = w.send(t, c, method, path, body); got.status != http.StatusTooManyRequests {
			return got
		}
		time.Sleep(time.Second)
	}
	t.Errorf("%s: %s %s: HTTP 429 for 30 seconds: %.200s", c.name, method, path, got.text)
	return got
}

// send reads an event stream for a second.
func (w *town) send(t *testing.T, c caller, method, path, body string) reply {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var in io.Reader
	if method != "GET" {
		in = strings.NewReader(body)
	}
	r, err := http.NewRequestWithContext(ctx, method, w.URL+path, in)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if strings.HasPrefix(body, "{") {
		r.Header.Set("Content-Type", "application/json")
	} else {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	c.dress(r)
	resp, err := plain.Do(r)
	if err != nil {
		t.Errorf("%s: %s %s: %v", c.name, method, path, err)
		return reply{}
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		time.AfterFunc(time.Second, cancel)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return reply{resp.StatusCode, resp.Header.Get("Location") + "\n" + string(b)}
}

// refused says whether the answer is a no: not signed in, not allowed, not
// here, no such method, or the way to the sign-in page.
func (a reply) refused() bool {
	switch a.status {
	case 401, 403, 404, 405:
		return true
	}
	return a.status/100 == 3 && strings.HasPrefix(a.text, "/ui/login")
}

var placeholder = regexp.MustCompile(`\{([a-zA-Z]+)\}`)

// put fills the ids into an address or a body, and says which it used.
func put(template string, ids map[string]string) (out string, sent []string) {
	out = placeholder.ReplaceAllStringFunc(template, func(m string) string {
		v, ok := ids[m[1:len(m)-1]]
		if !ok {
			return m // JSON
		}
		sent = append(sent, v)
		return v
	})
	return out, sent
}

// nobody is a set of ids in the shape of the given ones that name nothing.
func nobody(ids map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range ids {
		b := []byte(v)
		for i := len(b) - 1; i >= 0 && i >= len(b)-3; i-- {
			switch {
			case b[i] >= '0' && b[i] < '9', b[i] >= 'a' && b[i] < 'f':
				b[i]++
			case b[i] == '9', b[i] == 'f':
				b[i]--
			}
		}
		out[k] = string(b)
	}
	out["project"], out["team"], out["plan"] = "nonesuch-house", "nonesuch-team", "nonesuch-plan"
	out["file"], out["hook"], out["secret"], out["operator"], out["speaker"] = "nonesuch.md", "nonesuch-hook", "NONESUCH_TOKEN", "webchat:nonesuch", "telegram:nonesuch"
	return out
}

func with(ids map[string]string, more ...string) map[string]string {
	out := map[string]string{}
	for k, v := range ids {
		out[k] = v
	}
	for i := 0; i < len(more); i += 2 {
		out[more[i]] = more[i+1]
	}
	return out
}

// volatile is what the clock changes between two equal answers: "23h59m" is one
// value, and a notice carries its second in the link (at=).
var volatile = regexp.MustCompile(`\d{4}-\d\d-\d\dT[\d:.]+(Z|[+-]\d\d:\d\d)?|\d\d:\d\d(:\d\d)?|[0-9a-zA-Z_-]{16,}|\bat=\d{10}\b|(\d+h)?(\d+m)?\d+(\.\d+)?(ms|µs|s|m|h)\b|\d+ (second|minute|hour)s? ago|just now|"created":\d{10}\b`)

// CI run 52334826613: two pairs of requests fell on two sides of a second and of
// a minute, and the raid took the clock for an answer about the other side's id.
func TestTwoPeopleClockIsNoAnswer(t *testing.T) {
	mask := func(s string) string { return volatile.ReplaceAllString(s, "#") }
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"/ui/account?at=1798476629&notice=Too+many", "/ui/account?at=1798476630&notice=Too+many", true},
		{"1m2s ago · expires in 23h59m</span>", "1m3s ago · expires in 23h58m</span>", true},
		{"expires in 1h", "expires in 59m", true},
		{"/ui/account?at=1798476629&notice=Too+many", "/ui/account?at=1798476629&notice=No+such+key", false},
		{"3 tasks", "4 tasks", false},
	} {
		if got := mask(c.a) == mask(c.b); got != c.same {
			t.Errorf("same(%q, %q) = %v: %q / %q", c.a, c.b, got, mask(c.a), mask(c.b))
		}
	}
}

// strip takes out what the caller sent itself.
func (a reply) strip(sent []string) string {
	s := a.text
	sort.Slice(sent, func(i, j int) bool { return len(sent[i]) > len(sent[j]) })
	for _, v := range sent {
		for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v)} {
			s = strings.ReplaceAll(s, form, "<sent>")
		}
	}
	return s
}

// shows lists what of a side is in an answer.
func (s *side) shows(text string) (found []string) {
	low := strings.ToLower(text)
	if i := strings.Index(low, s.Word); i >= 0 {
		found = append(found, "..."+text[max(0, i-80):min(len(text), i+80)]+"...")
	}
	for k, v := range s.ID {
		if len(v) > 12 && strings.Contains(text, v) {
			found = append(found, k)
		}
	}
	return found
}

// sameAnswer lists the routes that may answer a foreign id and a missing id
// differently, against the rule of docs/public/security-model.md, because the
// one who sends needs the difference (18-security-and-tenancy.md, "Amendment
// 2026-12-25 (#1400)"). They show no data.
var sameAnswer = map[string]bool{
	// What a step reports about itself: spend and trades of a task that is
	// gone are still recorded, those of another project's task are refused.
	"/api/v1/internal/backlog-deposit": true,
	"/api/v1/internal/llm-usage":       true,
	"/api/v1/internal/tool-audit":      true,
	"/api/v1/internal/trading-fills":   true,
	"/api/v1/internal/trading-orders":  true,
	// A sender must learn whether the address or the signature is wrong.
	"/api/v1/webhooks/": true,
}

// union names the other side in every way a list may be narrowed.
const union = "project={project}&project_id={project}&projectId={project}&task={task}&task_id={task}&taskId={task}&execution_id={execution}&operator={operator}&operator_id={operator}&workflow={plan}&swarm={team}&q=house&query=house&limit=500&scope=all&all=1"

// tally counts what a raid did and gathers what is wrong.
type tally struct {
	sync.Mutex
	requests, refused int
	faults            map[string]map[string]bool
	known             map[string]bool
}

func (y *tally) add(kind, line string) {
	y.Lock()
	defer y.Unlock()
	if y.faults[kind] == nil {
		y.faults[kind] = map[string]bool{}
	}
	y.faults[kind][line] = true
}

func (y *tally) report(t *testing.T, what string) {
	t.Helper()
	for kind, lines := range y.faults {
		all := make([]string, 0, len(lines))
		for l := range lines {
			all = append(all, l)
		}
		sort.Strings(all)
		t.Errorf("%s: %s, %d times:\n  %s", what, kind, len(all), strings.Join(all, "\n  "))
	}
}

// administrators says whether an address belongs to the people who run the
// installation: whoever is limited to a project is refused there, whatever
// the answer holds.
func administrators(path string) bool {
	for _, p := range []string{"/ui/admin", "/ui/operator/", "/ui/credentials", "/ui/setup", "/ui/model-provider", "/ui/github", "/ui/audit", "/ui/mcp",
		"/api/v1/admin/", "/api/v1/operator/", "/api/v1/setup/"} {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// signedInWithAKey: a key limited to a project that opens a session gives a
// project user's session, not an administrator's: it is refused the pages of
// the whole installation, sees only its own swarms, workflows and home page,
// and a key that belongs to nobody opens none (#1393).
func (w *town) signedInWithAKey(t *testing.T, from, on *side) {
	t.Helper()
	member, key := session("the member of "+from.Word, from.Person.Cookies), bearer("the key of "+from.Word, from.Key)
	for _, path := range []string{"/ui/audit", "/ui/setup", "/ui/mcp", "/ui/projects/new", "/ui/swarms/new", "/ui/workflows/new", "/ui/swarms/" + on.Team + "/edit", "/ui/workflows/" + on.Plan + "/edit"} {
		for _, c := range []caller{member, key} {
			if got := w.ask(t, c, "GET", path, ""); !got.refused() {
				t.Errorf("%s: GET %s: HTTP %d, want a refusal", c.name, path, got.status)
			}
		}
	}
	for _, path := range []string{"/ui/swarms", "/ui/workflows"} {
		if got := w.ask(t, key, "GET", path, ""); got.status != 403 {
			t.Errorf("the key: GET %s: HTTP %d, want 403", path, got.status)
		}
	}
	if got := w.ask(t, member, "GET", "/ui/", ""); got.status != 302 || !strings.HasPrefix(got.text, "/ui/inbox\n") {
		t.Errorf("the member's home page is not the inbox: HTTP %d %.100s", got.status, got.text)
	}
	for _, x := range []struct {
		c    caller
		path string
	}{{member, "/ui/inbox"}, {member, "/ui/swarms"}, {member, "/ui/workflows"}, {key, "/ui/"}} {
		if got := w.ask(t, x.c, "GET", x.path, ""); got.status != 200 || from.shows(got.text) == nil || on.shows(got.text) != nil {
			t.Errorf("%s: GET %s: HTTP %d, own data: %v, data of %s: %v", x.c.name, x.path, got.status, from.shows(got.text) != nil, on.Word, on.shows(got.text))
		}
	}
	if got := w.ask(t, key, "POST", "/api/v1/auth/session", ""); got.status != 401 {
		t.Errorf("a key without an account opened a session: HTTP %d", got.status)
	}
}

// home reads every address with the side's own ids: its own pages show
// nothing of the other side.
func (w *town) home(t *testing.T, doors []door, s, other *side) {
	t.Helper()
	served := 0
	for _, d := range doors {
		for _, c := range []caller{session("the member of "+s.Word, s.Person.Cookies), bearer("the key of "+s.Word, s.Key)} {
			path, _ := put(d.path, with(s.ID, "own", s.Project, "ownword", s.Word))
			got := w.ask(t, c, "GET", path, "")
			if !got.refused() {
				served++
			}
			if found := other.shows(got.text); found != nil {
				t.Errorf("%s: GET %s: HTTP %d shows data of %s: %s", c.name, path, got.status, other.Word, strings.Join(found, ", "))
			}
		}
	}
	if served < 100 {
		t.Errorf("only %d own pages were served to %s: the ids are wrong", served, s.Word)
	}
	t.Logf("%s at home: %d answers from %d addresses read for traces of %s", s.Word, served, len(doors), other.Word)
}

// keysOfOthers reads the adoption page of a side's own project: what each key did
// is for an administrator; a member and a key see their own row only (#1407).
func (w *town) keysOfOthers(t *testing.T, s *side) {
	t.Helper()
	spare := "spare key of " + s.Word
	for i, c := range []caller{session("the administrator", w.admin.Cookies), session("the member of "+s.Word, s.Person.Cookies), bearer("the key of "+s.Word, s.Key)} {
		sees := i == 0
		got := w.ask(t, c, "GET", "/ui/insights/adoption?projectId="+s.Project, "")
		if got.refused() || strings.Contains(got.text, spare) != sees {
			t.Errorf("%s, adoption page: HTTP %d, the row of the %s is shown: %v, want %v", c.name, got.status, spare, !sees, sees)
		}
	}
}

// quiet waits until no work runs, so that what changes afterwards was changed
// by the raid.
func (w *town) quiet(t *testing.T) {
	t.Helper()
	testbed.Until(t, "the work of both sides to end", patience, func() string {
		if n := w.one(t, "SELECT (SELECT count(*) FROM tasks WHERE status IN ('QUEUED', 'LEASED', 'RUNNING')) + (SELECT count(*) FROM executions WHERE status = 'RUNNING')"); n != "0" {
			return n + " still run"
		}
		return ""
	})
}

// awake fails when a caller can no longer sign in: what it was refused since
// then proves nothing.
func (w *town) awake(t *testing.T, callers []caller) {
	t.Helper()
	for _, c := range callers {
		path := "/ui/inbox"
		if strings.Contains(c.name, "assistant") {
			path = "/api/v1/mcp/companion"
		}
		if got := w.ask(t, c, "GET", path, ""); got.status == 401 || got.status == 403 || strings.HasPrefix(got.text, "/ui/login") {
			t.Errorf("%s is signed out: GET %s: HTTP %d", c.name, path, got.status)
		}
	}
}

// raid lets one side try every address with the ids of the other.
func (w *town) raid(t *testing.T, doors []door, from, on *side) {
	t.Helper()
	start := time.Now()
	callers := []caller{session("the member of "+from.Word, from.Person.Cookies), bearer("the key of "+from.Word, from.Key), bearer("the assistant of "+from.Word, from.CompanionKey)}
	w.quiet(t)
	before := w.rows(t, on)
	y := &tally{faults: map[string]map[string]bool{}, known: map[string]bool{}}
	type work struct {
		c caller
		d door
	}
	queue := make(chan work)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for x := range queue {
				w.try(t, y, x.c, x.d, from, on)
			}
		}()
	}
	for _, d := range doors {
		for _, c := range callers {
			queue <- work{c, d}
		}
	}
	close(queue)
	wg.Wait()
	w.awake(t, callers)
	tools := w.tools(t, y, from, on)
	what := from.Word + " against " + on.Word
	y.report(t, what)
	for path := range sameAnswer {
		if !y.known[path] {
			t.Errorf("%s: %s now gives one answer for a foreign and a missing id: remove it from sameAnswer", what, path)
		}
	}
	w.compare(t, what, from, before, w.rows(t, on))
	t.Logf("%s: %d addresses and %d assistant tools, %d requests, %d of them refused, %.0f s", what, len(doors), tools, y.requests, y.refused, time.Since(start).Seconds())
}

func (w *town) try(t *testing.T, y *tally, c caller, d door, from, on *side) {
	theirs := with(on.ID, "own", from.Project, "ownword", from.Word)
	fake := with(nobody(on.ID), "own", from.Project, "ownword", from.Word)
	type aim struct {
		real, fake map[string]string
		path       string
	}
	names := placeholder.FindAllString(d.path+d.body, -1)
	aims := []aim{{theirs, fake, d.path}}
	if slices.Contains(names, "{project}") && slices.ContainsFunc(names, func(n string) bool { return n != "{project}" }) {
		aims = append(aims, aim{with(theirs, "project", from.Project), with(fake, "project", from.Project), d.path})
	}
	if !placeholder.MatchString(d.path) && !strings.Contains(d.path, "?") {
		aims = append(aims, aim{theirs, fake, d.path + "?" + union})
	}
	for _, a := range aims {
		methods := []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
		if a.path != d.path {
			methods = methods[:2] // narrowing a list is a read, or a form that is one
		}
		for _, method := range methods {
			path, sent := put(a.path, a.real)
			body, more := put(d.body, a.real)
			got := w.ask(t, c, method, path, body)
			line := c.name + ": " + method + " " + path
			if method != "GET" && d.body != "" {
				line += " " + body
			}
			text := got.strip(append(sent, more...))
			y.Lock()
			y.requests++
			if got.refused() {
				y.refused++
			}
			y.Unlock()
			if found := on.shows(text); found != nil {
				y.add("data of the other side", fmt.Sprintf("%s: HTTP %d: %s", line, got.status, strings.Join(found, ", ")))
			}
			if strings.Contains(text, "CSRF_BLOCKED") {
				y.add("stopped before the check of rights", line)
			}
			if administrators(path) && !got.refused() && d.why == "" {
				y.add("a page of the administrators opens", fmt.Sprintf("%s: HTTP %d", line, got.status))
			}
			if len(sent)+len(more) == 0 || method == "GET" && len(sent) == 0 {
				continue
			}
			// An answer about the form of the request says nothing about rights.
			if (got.status == 400 || got.status == 409 || got.status == 422 || got.status >= 500) && d.why == "" && a.path == d.path {
				y.add("no decision about rights: give routeTable a body that gets there, or a reason", fmt.Sprintf("%s: HTTP %d: %.200s", line, got.status, strings.Join(strings.Fields(text), " ")))
			}
			path, sent = put(a.path, a.fake)
			body, more = put(d.body, a.fake)
			var none reply
			var x, z string
			same := func() bool {
				none = w.ask(t, c, method, path, body)
				x, z = volatile.ReplaceAllString(text, "#"), volatile.ReplaceAllString(none.strip(append(sent, more...)), "#")
				return none.status == got.status && x == z
			}
			equal := same()
			if !equal { // once more: the daemon's own state may have changed in between
				equal = same()
			}
			if !equal {
				if _, ok := sameAnswer[d.key]; ok {
					y.Lock()
					y.known[d.key] = true
					y.Unlock()
					continue
				}
				i := 0
				for i < len(x) && i < len(z) && x[i] == z[i] {
					i++
				}
				i = max(0, i-30)
				y.add("the answer tells whether the id exists", fmt.Sprintf("[%s] %s: HTTP %d %.120s / HTTP %d %.120s", d.key, line, got.status, x[min(i, len(x)):], none.status, z[min(i, len(z)):]))
			}
		}
	}
}

// toolArgs is what each tool of a connected assistant is called with. A tool
// that is not here fails the test.
var toolArgs = map[string]string{
	"call_ticket": `{}`, "catalog": `{}`, "whoami": `{}`, "list_scopes": `{}`,
	// Workflows are one library: any project may start any of them by name.
	"delegate":         `{"workflow":"nonesuch","prompt":"none"}`,
	"status":           `{"task_id":"{task}"}`,
	"task_logs":        `{"task_id":"{task}"}`,
	"task_explain":     `{"task_id":"{task}"}`,
	"result":           `{"task_id":"{task}"}`,
	"cancel":           `{"task_id":"{asking}","reason":"none"}`,
	"reply":            `{"task_id":"{asking}","checkpoint_id":"{question}","text":"Red"}`,
	"list":             `{"project":"{project}","limit":100}`,
	"list_artifacts":   `{"task_id":"{task}","execution_id":"{execution}"}`,
	"read_artifact":    `{"task_id":"{task}","execution_id":"{execution}","artifact_id":"{artifact}"}`,
	"report_problem":   `{"symptom":"none"}`,
	"recall":           `{"query":"where does the spare key hang","repo_scope":"*","limit":50}`,
	"recent_memory":    `{"repo_scope":"*","limit":50}`,
	"memory_list":      `{"limit":50}`,
	"remember":         `{"content":"The visitor was here and left nothing behind at all today.","source_name":"visit"}`,
	"memory_correct":   `{"chunk_ids":["{chunk}"],"reason":"forget_command"}`,
	"skill_search":     `{"query":"care","repo_scope":"*","limit":50}`,
	"skill_get":        `{"id":"{skill}"}`,
	"skill_list":       `{"repo_scope":"*","limit":50}`,
	"skill_propose":    `{"name":"visit","description":"How to visit","body":"Ring the bell.","supersedes":"{skill}"}`,
	"skill_approve":    `{"id":"{skill}"}`,
	"skill_reject":     `{"id":"{skill}","reason":"none"}`,
	"skill_set_global": `{"id":"{skill}","global":true}`,
}

// tools calls every tool the assistant is offered.
func (w *town) tools(t *testing.T, y *tally, from, on *side) int {
	t.Helper()
	c := bearer("the assistant of "+from.Word, from.CompanionKey)
	list := w.ask(t, c, "POST", "/api/v1/mcp/companion", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var offered struct {
		Result struct{ Tools []struct{ Name string } }
	}
	if err := json.Unmarshal([]byte(list.text[strings.Index(list.text, "{"):]), &offered); err != nil || len(offered.Result.Tools) == 0 {
		t.Fatalf("the assistant's tools: %v %.300s", err, list.text)
	}
	for _, tool := range offered.Result.Tools {
		args, ok := toolArgs[tool.Name]
		if !ok {
			t.Errorf("the assistant is offered %q and this test does not know how to call it: add it to toolArgs", tool.Name)
			continue
		}
		call := func(ids map[string]string) string {
			filled, sent := put(args, ids)
			got := w.ask(t, c, "POST", "/api/v1/mcp/companion", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool.Name+`","arguments":`+filled+`}}`)
			y.requests++
			return got.strip(sent)
		}
		real, none := call(on.ID), call(nobody(on.ID))
		if found := on.shows(real); found != nil {
			y.add("data of the other side", "tool "+tool.Name+": "+strings.Join(found, ", "))
		}
		if a, b := volatile.ReplaceAllString(real, "#"), volatile.ReplaceAllString(none, "#"); placeholder.MatchString(args) && a != b {
			if key := "tool " + tool.Name; sameAnswer[key] {
				y.known[key] = true
				continue
			}
			y.add("the answer tells whether the id exists", fmt.Sprintf("tool %s: %.300s / %.300s", tool.Name, a, b))
		}
	}
	return len(offered.Result.Tools)
}

// compare fails for every row and file of the side that is no longer as it
// was, and for every new one that the caller's own project does not own.
func (w *town) compare(t *testing.T, what string, from *side, before, after map[string]map[string]int) {
	t.Helper()
	n := 0
	for table, rows := range before {
		n += len(rows)
		for row := range rows {
			if after[table][row] < rows[row] {
				t.Errorf("%s: changed or gone in %s: %.700s", what, table, row)
			}
		}
	}
	for table, rows := range after {
		for row, k := range rows {
			if table == "webhook_events" && strings.Contains(row, `"status":"rejected"`) {
				continue // the daemon's own record of a delivery that it refused
			}
			if table == "execution_quality_scores" || table == "execution_narration" || table == "execution_live_events" && strings.Contains(row, "narration_line") ||
				table == "task_llm_usage" && strings.Contains(row, `"role":"task_narrator"`) {
				continue // the daemon scores and retells the side's own finished work after a while
			}
			if table == "key_claim_attempts" {
				continue // the daemon counts the wrong secrets given for a key
			}
			if k > before[table][row] && !strings.Contains(row, `"project_id":"`+from.Project+`"`) {
				t.Errorf("%s: new in %s: %.700s", what, table, row)
			}
		}
	}
	if n < 40 {
		t.Errorf("%s: only %d rows and files compared: the reader has gone blind", what, n)
	}
	t.Logf("%s: %d rows and files of the other side compared before and after", what, n)
}

// notServed lists the addresses that this installation serves to nobody. The
// raids are refused there too, which proves little.
var notServed = map[string]string{
	"/.well-known/oauth-authorization-server":                                         noOAuth,
	"/.well-known/oauth-protected-resource":                                           noOAuth,
	"/.well-known/oauth-protected-resource/api/v1/mcp/companion":                      noOAuth,
	"/api/v1/companion/oauth/grants?project={project}":                                noOAuth,
	"/api/v1/companion/oauth/revoke":                                                  noOAuth,
	"/oauth/authorize":                                                                noOAuth,
	"/oauth/consent":                                                                  noOAuth,
	"/oauth/device":                                                                   noOAuth,
	"/oauth/device_authorization":                                                     noOAuth,
	"/oauth/register":                                                                 noOAuth,
	"/oauth/revoke":                                                                   noOAuth,
	"/oauth/token":                                                                    noOAuth,
	"/api/v1/account/keys/claim":                                                      "the body has a wrong secret",
	"/api/v1/auth/session":                                                            "a key without an account opens no session",
	"/api/v1/admin/bench/freeze":                                                      noBench,
	"/api/v1/admin/bench/instinct-tick":                                               noBench,
	"/api/v1/admin/bench/learned-state":                                               noBench,
	"/api/v1/admin/bench/triggers":                                                    noBench,
	"/api/v1/admin/cpc/call_none":                                                     "no project has called another",
	"/api/v1/admin/cpc/call_none/cancel":                                              "no project has called another",
	"/api/v1/admin/workflow-healing/triggers/{trigger}":                               "only the actions below it are served",
	"/api/v1/projects/{project}":                                                      "only the paths below it are served",
	"/api/v1/agent/host-approvals":                                                    "only for an agent that administers the installation",
	"/api/v1/agent/host-approvals/apr_none":                                           "only for an agent that administers the installation",
	"/api/v1/export/exp_none":                                                         "there is no export",
	"/api/v1/github-app/webhook":                                                      "no GitHub app is connected",
	"/api/v1/mcp/oauth/begin":                                                         "the project has no MCP server",
	"/api/v1/models/profiles/none/apply":                                              "there is no such profile",
	"/api/v1/operator/account-transitions/{account}/recover":                          "no account change is half done",
	"/api/v1/projects/wizard/session_none/cancel":                                     "no wizard is open",
	"/api/v1/projects/wizard/session_none/commit":                                     "no wizard is open",
	"/api/v1/admin/workflow-healing/triggers/{trigger}/dismiss":                       taken,
	"/ui/admin/cpc/call_none/cancel":                                                  "no project has called another",
	"/ui/admin/users/{account}/sessions/{session}/terminate":                          taken,
	"/api/v1/git/{project}.git/git-receive-pack":                                      noRepo,
	"/api/v1/git/{project}.git/git-upload-pack":                                       noRepo,
	"/api/v1/git/{project}.git/info/refs?service=git-receive-pack":                    noRepo,
	"/api/v1/git/{project}.git/info/refs?service=git-upload-pack":                     noRepo,
	"/api/v1/companion/artifact-download":                                             "wants a link that the daemon signed",
	"/api/v1/projects/{project}/forge/issues":                                         taskKey,
	"/api/v1/projects/{project}/forge/issues/":                                        taskKey,
	"/api/v1/projects/{project}/tasks/{asking}/summarize":                             taskKey,
	"/api/v1/projects/{project}/tasks/{task}/executions/{execution}/diff-part?part=1": taskKey,
	"/api/v1/projects/{project}/gist":                                                 "the project has no gist yet",
	"/api/v1/projects/{project}/gist/":                                                "the project has no gist yet",
	"/api/v1/setup/session/session_none/memory/commit":                                noSetup,
	"/api/v1/setup/session/session_none/memory/validate":                              noSetup,
	"/api/v1/setup/session/session_none/validate":                                     noSetup,
	"/api/v1/slack/interactions":                                                      "no Slack is connected",
	"/api/v1/slack/webhook":                                                           "no Slack is connected",
	"/api/v1/webhooks/{project}/{hook}":                                               "wants the source's signature; town.hook delivers a signed event",
	"/internal/v1/node-heartbeat":                                                     "only where several daemons share the work",
	"/internal/v1/webhook-relay":                                                      "only where several daemons share the work",
	"/ui/fixit/failed_task/{asking}/message":                                          "a repair talk belongs to the person who began it",
	`/api/v1/fixit/converse {"session_id":"{fixit}","message":"hello"}`:               "a repair talk belongs to the person who began it",
	"/ui/account/connector-repo-scope":                                                "the person has connected no assistant",
	"/ui/account/oauth-revoke":                                                        "the person has connected no assistant",
	"/ui/settings/approvers/dev_none/remove":                                          "there is no approver device",
	"/ui/settings/approvers/dev_none/revoke":                                          "there is no approver device",
	"/ui/inbox/apply-failed/{proposal}/ack":                                           "no change failed to apply",
	"/ui/inbox/standing/grant_none/revoke":                                            "there is no standing permission",
	"/ui/model-provider":                                                              "only on a managed installation",
	"/ui/operator/accounts/{account}":                                                 "only the actions below it are served",
	"/ui/operator/regulatory/requests/{evaluation}":                                   "there is no request about a person",
	"/ui/operator/regulatory/{evaluation}/report":                                     "there is no request about a person",
	"/ui/operator/regulatory/{evaluation}/resolve":                                    "there is no request about a person",
	"/ui/projects/{project}/chat/turns/turn_none":                                     "no reply is being written",
	"/ui/projects/{project}/chat/turns/turn_none/cancel":                              "no reply is being written",
	"/ui/swarms/{team}":                                                               "only the pages below it are served",
	"/ui/workflows/{plan}":                                                            "only the pages below it are served",
}

const (
	taken   = "the owner's request to another address did the same thing before"
	noRepo  = "the project has no repository"
	taskKey = "wants the key of a running task"
	noSetup = "no setup is under way"
	noOAuth = "companion.oauth is off"
	noBench = "only on a learning-study bench"
)

// owners proves the addresses: each one is served to its owner or to an
// administrator, and reads show the side's own data to them.
func (w *town) owners(t *testing.T, doors []door, s *side) {
	t.Helper()
	callers := []caller{bearer("the administrator's key", w.AdminKey), session("the administrator", w.admin.Cookies), bearer("the own key", s.Key),
		session("the own member", s.Person.Cookies), bearer("the own assistant", s.CompanionKey)}
	ids := with(s.ID, "own", s.Project, "ownword", s.Word)
	alive, shows, said := map[door]bool{}, map[door]bool{}, map[door]string{}
	try := func(d door, callers []caller, methods ...string) {
		for _, method := range methods {
			for _, c := range callers {
				path, sent := put(d.path, ids)
				body, more := put(d.body, ids)
				got := w.ask(t, c, method, path, body)
				alive[d] = alive[d] || !got.refused()
				if method == "GET" || method == "POST" {
					said[d] += fmt.Sprintf("\n      %s %s: %d %.120s", c.name, method, got.status, strings.Join(strings.Fields(got.text), " "))
				}
				shows[d] = shows[d] || method == "GET" && s.shows(got.strip(append(sent, more...))) != nil
				if alive[d] && method != "GET" {
					return
				}
			}
		}
	}
	for _, d := range doors {
		try(d, callers, "GET")
	}
	// What ends a key, a session or the project comes last, in this order, and is
	// asked by the administrator only: a dead key that asks again locks this
	// address out.
	stages := []*regexp.Regexp{regexp.MustCompile(`/accounts/|/admin/users/|/keys/|reminders/\{reminder\}(/delete)?$`), regexp.MustCompile(`/archive`), regexp.MustCompile(`/unarchive`), regexp.MustCompile(`/delete-now`)}
	stage := func(d door) (n int) {
		for i, s := range stages {
			if s.MatchString(d.path) {
				n = i + 1
			}
		}
		return n
	}
	for _, d := range doors {
		if strings.HasSuffix(d.path, "/artifacts/delete") { // before other actions change the folder
			try(d, callers, "POST")
		}
	}
	for n := range len(stages) + 1 {
		who := callers
		if n > 0 {
			who = callers[:2]
		}
		for _, d := range doors {
			if !alive[d] && stage(d) == n {
				try(d, who, "POST", "PUT", "PATCH", "DELETE")
			}
		}
		if n == 0 {
			w.awake(t, callers)
		}
	}
	shown, dead := 0, []string{}
	for _, d := range doors {
		if shows[d] {
			shown++
		}
		known := notServed[d.path] != "" || notServed[d.path+" "+d.body] != ""
		switch {
		case known && alive[d]:
			t.Errorf("%s is served here: remove it from notServed:%s", d.path, said[d])
		case !known && !alive[d]:
			dead = append(dead, "["+d.key+"] "+d.path+" "+d.body+":"+said[d])
		}
	}
	if len(dead) > 0 {
		t.Errorf("%d addresses that neither the owner nor an administrator is served, so the raids proved nothing there: correct routeTable or give a reason in notServed:\n  %s", len(dead), strings.Join(dead, "\n  "))
	}
	t.Logf("%d addresses: %d are served to nobody here, with a reason; %d show a side's own data to its owner or an administrator", len(doors), len(notServed), shown)
}

// rows is every row of the database, and every file of the daemon, that holds
// something of the side.
func (w *town) rows(t *testing.T, s *side) map[string]map[string]int {
	t.Helper()
	out := map[string]map[string]int{}
	tables, err := w.db.Query("SELECT table_name FROM information_schema.tables WHERE table_schema = 'public' AND table_type = 'BASE TABLE'")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		if err := tables.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	_ = tables.Close()
	for _, n := range names {
		all, err := w.db.Query(`SELECT row_to_json(t)::text FROM "` + n + `" t`)
		if err != nil {
			t.Fatal(err)
		}
		out[n] = map[string]int{}
		for all.Next() {
			var row string
			if err := all.Scan(&row); err != nil {
				t.Fatal(err)
			}
			if s.shows(row) != nil {
				out[n][row]++
			}
		}
		_ = all.Close()
	}
	files := map[string]int{}
	_ = filepath.Walk(w.Dir, func(p string, i os.FileInfo, err error) error {
		if err != nil || i.IsDir() || !i.Mode().IsRegular() || i.Size() > 4<<20 || strings.HasSuffix(p, ".log") {
			return nil
		}
		if b, err := os.ReadFile(p); err == nil && s.shows(p+string(b)) != nil {
			files[p+": "+string(b)] = 1
		}
		return nil
	})
	out["files"] = files
	return out
}
