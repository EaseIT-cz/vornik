//go:build e2e_ui

package ui

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/testutil/testenv"
	"vornik.io/vornik/test/e2e/testbed"
)

// shared is one daemon for every test here that does not need its own.
var shared struct {
	sync.Mutex
	w             *testbed.World
	x             *testbed.Example
	admin, viewer *testbed.Person
	execution     string
}

func TestMain(m *testing.M) {
	os.Exit(testenv.Main(m, func(m *testing.M) int {
		if err := startBrowser(); err != nil {
			fmt.Fprintln(os.Stderr, "FAIL:", err)
			return 1
		}
		code := testbed.Main(m)
		oneBrowser.stop()
		if shared.w != nil {
			shared.w.Close(code != 0)
		}
		return code
	}))
}

// console starts the shared daemon at its first use: the Enterprise edition,
// whose pages include every Community one, or Community in its own tree.
func console(t *testing.T) *testbed.World {
	t.Helper()
	shared.Lock()
	defer shared.Unlock()
	if shared.w == nil {
		w, err := testbed.New(testbed.Options{Enterprise: testbed.HasEnterprise()})
		if err != nil {
			if w != nil {
				w.Close(true)
			}
			t.Fatal(err)
		}
		shared.w = w
	}
	return shared.w
}

// example is the example data on the shared daemon, made at its first use.
func example(t *testing.T) *testbed.Example {
	t.Helper()
	w := console(t)
	shared.Lock()
	defer shared.Unlock()
	if shared.x == nil {
		x := w.Seed(t)
		shared.admin, shared.viewer = w.SignIn(t, testbed.Administrator), w.SignIn(t, testbed.Viewer, testbed.Shop)
		if err := w.DB(t).QueryRow("SELECT id FROM executions WHERE task_id = ?", x.TaskDone).Scan(&shared.execution); err != nil {
			t.Fatal(err)
		}
		shared.x = x
	}
	return shared.x
}

// pagesOfTheConsole is every address the sweep opens, from the console's own
// source. A new address is opened without a line here when it is a mux
// pattern, or a piece after one of the bases; anything else fails the test
// until it has an example address or a reason.
func pagesOfTheConsole(t *testing.T) []string {
	t.Helper()
	x := shared.x
	bases := map[string]string{ // router -> the example its pieces are added to
		"adminRouter":     "/ui/admin",
		"projectRouter":   "/ui/projects/" + testbed.Shop,
		"swarmRouter":     "/ui/swarms/e2e-swarm",
		"workflowRouter":  "/ui/workflows/" + testbed.WorkflowAnswer,
		"taskRouter":      "/ui/tasks/" + x.TaskDone,
		"executionRouter": "/ui/executions/" + shared.execution,
	}
	examples := map[string][]string{ // what a piece or a prefix pattern stands for
		"/projects/": {"/ui/projects/" + testbed.Shop},
		"/tasks/": {"/ui/tasks/" + x.TaskDone, "/ui/tasks/" + x.TaskFailed, "/ui/tasks/" + x.TaskAsking,
			"/ui/tasks/" + x.TaskApproval},
		"/executions/":                      {"/ui/executions/" + shared.execution},
		"/missions/":                        missionPages(x),
		"/integrations/":                    {"/ui/integrations/telegram", "/ui/integrations/email", "/ui/integrations/slack"},
		"/fixit/":                           {"/ui/fixit/task/" + x.TaskFailed},
		"Missions new":                      {"/ui/missions/new"},
		"GitHubAppRouter /github/installed": {"/ui/github/installed"},
		"projectRouter new":                 {"/ui/projects/new"},
		"projectRouter new/wizard":          {"/ui/projects/new/wizard"},
		"swarmRouter new":                   {"/ui/swarms/new"},
		"workflowRouter new":                {"/ui/workflows/new"},
		"memoryRouter operators":            {"/ui/memory/operators"},
		"adminRouter /blackbox/":            {"/ui/admin/blackbox/" + x.TaskDone},
		"adminRouter /blackbox/compare/":    {"/ui/admin/blackbox/compare/" + x.TaskDone + "/" + x.TaskFailed},
	}
	patterns, pieces := consoleRoutes(t)
	if len(patterns) < 50 || len(pieces) < 100 {
		t.Fatalf("found %d patterns and %d pieces in internal/ui: the reader has gone blind", len(patterns), len(pieces))
	}
	seen, used := map[string]bool{}, map[string]bool{}
	var pages []string
	take := func(key string, automatic string) {
		if reason, ok := notAPage[key]; ok {
			used[key] = true
			if len(reason) < 5 {
				t.Errorf("%s: an exception needs a reason", key)
			}
			return
		}
		addresses := examples[key]
		if addresses == nil && automatic != "" {
			addresses = []string{automatic}
		}
		if addresses == nil {
			t.Errorf("internal/ui serves %q and the sweep does not know an address for it: give an example in examples, or a reason in notAPage", key)
		}
		for _, a := range addresses {
			if a = strings.TrimSuffix(a, "/"); !seen[a] {
				seen[a] = true
				pages = append(pages, a)
			}
		}
	}
	for _, p := range patterns {
		automatic := "/ui" + p
		if p != "/" && strings.HasSuffix(p, "/") {
			automatic = ""
		}
		take(p, automatic)
	}
	for _, p := range pieces {
		router, piece, _ := strings.Cut(p, " ")
		automatic := ""
		if base := bases[router]; base != "" && strings.HasPrefix(piece, "/") {
			automatic = base + piece
			// "/keys/" beside "/keys" is the same page; alone it is a prefix.
			if strings.HasSuffix(piece, "/") && !contains(pieces, strings.TrimSuffix(p, "/")) {
				automatic = ""
			}
		}
		take(p, automatic)
	}
	for key := range notAPage {
		if !used[key] {
			t.Errorf("notAPage has %q, which internal/ui no longer serves: remove it", key)
		}
	}
	sort.Strings(pages)
	return pages
}

func missionPages(x *testbed.Example) (out []string) {
	for _, id := range []string{x.MissionActive, x.MissionAsking, x.MissionAsleep, x.MissionPaused, x.MissionEnded} {
		out = append(out, "/ui/missions/"+testbed.Shop+"/"+id)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, l := range list {
		if l == s {
			return true
		}
	}
	return false
}

const postOnly = "takes a POST only"

// notAPage are the addresses the sweep does not open, each with its reason.
var notAPage = map[string]string{
	"/assistant/draft":                 postOnly,
	"/executions-bulk/cancel":          postOnly,
	"/tasks-bulk/cancel":               postOnly,
	"/tasks-bulk/close":                postOnly,
	"/tasks-bulk/retry":                postOnly,
	"/inbox/apply-failed/":             postOnly,
	"/inbox/broker-action/":            postOnly,
	"/inbox/broker-actions/batch":      postOnly,
	"/inbox/notices/":                  postOnly,
	"/inbox/standing/":                 postOnly,
	"/inbox/web-write/":                postOnly,
	"/model-provider":                  "for managed hosting only, answers 404 elsewhere",
	"/logout":                          postOnly,
	"/account/":                        postOnly,
	"/admin/control-plane/mcp/connect": postOnly,
	"/admin/":                          "prefix of the adminRouter pieces below",
	"/github/":                         "prefix of the GitHubAppRouter pieces below",
	"/memory/":                         "prefix of the memoryRouter pieces below",
	"/swarms/":                         "prefix of the swarmRouter pieces below",
	"/workflows/":                      "prefix of the workflowRouter pieces below",
	"/operator/accounts/":              postOnly,
	"/operator/regulatory/":            "prefix of the operatorRegulatoryRouter pieces below",
	"/reminders/":                      postOnly,
	"/settings/approvers/":             "prefix of the Approvers pieces below",
	"/artifacts/":                      "a file, not a page; the journey that reads a result opens one",
	"/static/":                         "files, loaded by every page",
	"/static/sw.js":                    "a script, loaded by every page",
	"/static/approve-push-sw.js":       "a script of the phone's approver page",
	"/palette/search":                  "JSON for the command palette",
	"/companion/":                      "the same page as /companion",
	"ApproverNoticeRouter /ack":        postOnly,
	"ApproverNoticeRouter /dismiss":    postOnly,
	"ApproverNoticeRouter /inbox/apply-failed/":   postOnly,
	"ApproverNoticeRouter /inbox/notices/":        postOnly,
	"Approvers /remove":                           postOnly,
	"Approvers /revoke":                           postOnly,
	"Approvers pair":                              postOnly,
	"Missions jobs":                               postOnly,
	"MyAccountAction /claim-key":                  postOnly,
	"MyAccountAction /connector-repo-scope":       postOnly,
	"MyAccountAction /link-code":                  postOnly,
	"MyAccountAction /oauth-revoke":               postOnly,
	"MyAccountAction /unlink":                     postOnly,
	"adminRouter /blackbox/overrides/delete":      postOnly,
	"adminRouter /blackbox/overrides/save":        postOnly,
	"adminRouter /blackbox/triggers/bulk-dismiss": postOnly,
	"adminRouter /cancel":                         postOnly,
	"adminRouter /models/withdraw":                postOnly,
	"adminRouter /retire":                         postOnly,
	"adminRouter /control-plane/mcp":              postOnly,
	"adminRouter /control-plane/mcp/":             postOnly,
	"adminRouter /control-plane/mcp/probe":        postOnly,
	"adminRouter /control-plane/mcp/probe/":       postOnly,
	"adminRouter /control-plane/mcp/use":          postOnly,
	"adminRouter /control-plane/mcp/use/":         postOnly,
	"adminRouter /control-plane/diagnose":         postOnly,
	"adminRouter /control-plane/diagnose/":        postOnly,
	"adminRouter /users/":                         postOnly,
	"adminRouter /cpc/":                           postOnly,
	"adminRouter /instincts/":                     postOnly,
	"brokerActionInboxRouter approve":             postOnly,
	"brokerActionInboxRouter approve-grant":       postOnly,
	"brokerActionInboxRouter reject":              postOnly,
	"webWriteInboxRouter approve":                 postOnly,
	"webWriteInboxRouter reject":                  postOnly,
	"executionRouter /cancel":                     postOnly,
	"executionRouter /retry-from-step":            postOnly,
	"fixItDoctorRouter /actions/":                 postOnly,
	"fixItDoctorRouter /actions/rollback":         postOnly,
	"fixItDoctorRouter /apply":                    postOnly,
	"fixItDoctorRouter /message":                  postOnly,
	"GitHubAppRouter /github/repos/":              postOnly,
	"GitHubAppRouter /github/manifest":            postOnly,
	"githubAppRouterRest /github/forget":          postOnly,
	"integrationsRouter assist":                   postOnly,
	"integrationsRouter probe":                    postOnly,
	"integrationsRouter recheck":                  postOnly,
	"integrationsRouter save":                     postOnly,
	"memoryRouter evict":                          postOnly,
	"memoryRouter inspect":                        postOnly,
	"memoryRouter quarantine":                     postOnly,
	"memoryRouter rollback":                       postOnly,
	"memoryRouter search":                         postOnly,
	"operatorRegulatoryRouter /resolve":           postOnly,
	"projectRouter /archive":                      postOnly,
	"projectRouter /artifacts/delete":             postOnly,
	"projectRouter /chat/messages":                postOnly,
	"projectRouter /chat/reset":                   postOnly,
	"projectRouter /chat/turns":                   postOnly,
	"projectRouter /delete-now":                   postOnly,
	"projectRouter /git/toggle":                   postOnly,
	"projectRouter /re-extract":                   postOnly,
	"projectRouter /setup/secrets":                postOnly,
	"projectRouter /setup/smoke":                  postOnly,
	"projectRouter /unarchive":                    postOnly,
	"projectRouter /wizard":                       postOnly,
	"projectRouter cancel":                        postOnly,
	"projectRouter new/wizard/graph-preview":      postOnly,
	"swarmRouter /delete":                         postOnly,
	"taskRouter /amend":                           postOnly,
	"taskRouter /answer":                          postOnly,
	"taskRouter /approve":                         postOnly,
	"taskRouter /cancel":                          postOnly,
	"taskRouter /close":                           postOnly,
	"taskRouter /directive":                       postOnly,
	"taskRouter /message":                         postOnly,
	"taskRouter /pause":                           postOnly,
	"taskRouter /post-mortem":                     postOnly,
	"taskRouter /rate":                            postOnly,
	"taskRouter /reject":                          postOnly,
	"taskRouter /resume":                          postOnly,
	"taskRouter /retry":                           postOnly,
	"taskRouter /send":                            postOnly,
	"taskRouter /artifacts/":                      postOnly,
	"workflowRouter /clone":                       postOnly,
	"workflowRouter /delete":                      postOnly,
	"workflowRouter /graph/edge":                  postOnly,
	"workflowRouter /graph/edge/delete":           postOnly,
	"workflowRouter /graph/entrypoint":            postOnly,
	"workflowRouter /graph/node":                  postOnly,
	"workflowRouter /graph/node/delete":           postOnly,
	"ArtifactDownload ..":                         "refuses a path that climbs, no address",
	"Dashboard /ui":                               "the page of the pattern /",
	"Dashboard /ui/":                              "the page of the pattern /",
	"GitHubAppRouter /github":                     "the page of the pattern /github",
	"githubAppRouterRest /github/callback":        "GitHub sends the browser here with a code; needs GitHub",
	"memoryRouter entities":                       "needs memory, which SQLite has not",
	"memoryRouter epochs":                         "needs memory, which SQLite has not",
	"memoryRouter older":                          "needs memory, which SQLite has not",
	"memoryRouter subgraph":                       "needs memory, which SQLite has not",
	"memoryRouter operators/":                     "the same page as operators",
	"adminRouter /memory/firewall/chunks/":        "needs memory, which SQLite has not",
	"adminRouter /agents/":                        "needs an agent namespace; no example yet",
	"adminRouter /blackbox/triggers/":             "needs a failure the healing found; no example yet",
	"adminRouter /blackbox/candidates/":           "needs a failure the healing found; no example yet",
	"adminRouter /workflow-proposals/":            "needs a proposed workflow change; no example yet",
	"operatorRegulatoryRouter /report":            "needs a data request; no example yet",
	"operatorRegulatoryRouter requests/":          "needs a data request; no example yet",
	"projectRouter /documents/":                   "needs an extracted document; no example yet",
	"projectRouter /setup/checks/":                "a fragment of the setup page",
	"projectRouter /chat/turns/":                  "a fragment of the chat page",
	"projectRouter /chat/notices":                 "a fragment of the chat page",
	"projectRouter /artifacts/raw":                "a file, not a page",
	"projectRouter /mcp-tools":                    "a fragment of the project page",
	"swarmRouter /schema/role":                    "a fragment of the form page",
	"workflowRouter /schema/step":                 "a fragment of the form page",
	"taskRouter /events":                          "an event stream",
	"taskRouter /logs/stream":                     "an event stream",
	"taskRouter /status":                          "a fragment of the task page",
	"executionRouter /status":                     "a fragment of the execution page",
}

// checkPage is what every page is held to beside what tab.watch collects.
// The accessibility checks are the cheap ones: a language, a title, names for
// pictures, fields and controls, and no id twice.
const checkPage = `(() => {
  const out = [];
  const shown = e => { const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility !== 'hidden'; };
  const what = e => e.outerHTML.replace(/\s+/g, ' ').slice(0, 160);
  const byId = (e, a) => (e.getAttribute(a) || '').split(/\s+/).map(i => document.getElementById(i)).filter(Boolean).map(n => n.textContent).join('');
  const field = e => ((e.getAttribute('aria-label') || '') + byId(e, 'aria-labelledby') + (e.title || '')).trim() || (e.labels && [...e.labels].some(l => l.textContent.trim())) || e.placeholder;
  const name = e => ((e.getAttribute('aria-label') || '') + byId(e, 'aria-labelledby') + (e.title || '') + (e.innerText || e.textContent || '') +
    [...e.querySelectorAll('img[alt]')].map(i => i.alt).join('') + [...e.querySelectorAll('[aria-label],svg title')].map(i => i.getAttribute('aria-label') || i.textContent).join('')).trim();
  if (!document.documentElement.lang) out.push('the page names no language');
  if (!document.title.trim()) out.push('the page has no title');
  const wide = document.documentElement.scrollWidth - window.innerWidth;
  if (window.innerWidth <= 400 && wide > 0) {
    const far = [...document.querySelectorAll('body *')].filter(e => shown(e) && e.getBoundingClientRect().right > window.innerWidth + 1)
      .filter(e => { for (let p = e.parentElement; p && p !== document.body; p = p.parentElement) if (getComputedStyle(p).overflowX !== 'visible') return false; return true; });
    out.push('scrolls sideways by ' + wide + ' px: ' + (far.length ? what(far[far.length - 1]) : '?'));
  }
  const ids = {};
  for (const e of document.querySelectorAll('[id]')) { ids[e.id] = (ids[e.id] || 0) + 1; }
  for (const i in ids) if (ids[i] > 1) out.push('id "' + i + '" is there ' + ids[i] + ' times');
  for (const e of document.images) if (!e.hasAttribute('alt')) out.push('a picture without alt: ' + what(e));
  for (const e of document.querySelectorAll('input:not([type=hidden]):not([type=submit]):not([type=button]),select,textarea'))
    if (shown(e) && !field(e)) out.push('a field without a name: ' + what(e));
  for (const e of document.querySelectorAll('button,a[href],[role=button]')) if (shown(e) && !name(e)) out.push('a control without a name: ' + what(e));
  // The Send of the Fix-It Doctor had classes that no stylesheet knows (2026-12-26).
  for (const e of document.querySelectorAll('main button[type=submit]:not([role=switch])')) {
    const s = getComputedStyle(e);
    if (shown(e) && !e.querySelector('svg') && s.backgroundColor === 'rgba(0, 0, 0, 0)' && s.borderTopWidth === '0px' && s.textDecorationLine === 'none' && s.color === getComputedStyle(e.parentElement).color)
      out.push('a button that looks like plain text: ' + what(e));
  }
  // The names in the memory pipeline's drawing could not be read (GitHub #1581).
  for (const svg of document.querySelectorAll('svg')) {
    const words = [...svg.querySelectorAll('text')].filter(e => e.textContent.trim() && e.checkVisibility({visibilityProperty: true, opacityProperty: true}))
      .map(e => ({name: e.textContent.trim().slice(0, 40), r: e.getBoundingClientRect()})).filter(w => w.r.width > 0);
    for (let i = 0; i < words.length; i++) for (let j = i + 1; j < words.length; j++) {
      const a = words[i].r, b = words[j].r;
      if (Math.min(a.right, b.right) - Math.max(a.left, b.left) > 2 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 2)
        out.push('words over each other in a drawing: ' + words[i].name + ' / ' + words[j].name);
    }
  }
  return out;
})()`

// The links of a page, without those the page hides from this person.
const linksOfPage = `[...document.querySelectorAll('a[href]')].filter(a => {
  const area = a.closest('[data-panel]');
  return !a.closest('[data-admin-link].hidden') && !(area && document.querySelector('[data-rail="' + area.dataset.panel + '"].hidden'));
}).map(a => a.href.baseVal !== undefined ? new URL(a.href.baseVal, location).href : a.href).filter(h => h.startsWith(location.origin)).map(h => h.slice(location.origin.length).split('#')[0])`

// TestEveryPage opens every page of the console as an administrator and as a
// person with viewing rights, on both screens, and follows every link.
func TestEveryPage(t *testing.T) {
	example(t)
	pages := pagesOfTheConsole(t)
	if t.Failed() {
		return
	}
	if testbed.HasEnterprise() {
		// Found by this sweep on 2026-12-28, only when the action was among the
		// newest: its name left the box of /ui/admin on a phone held sideways.
		if _, err := shared.w.DB(t).Exec(`INSERT OR REPLACE INTO admin_audit (id, ts, principal, source, action, target) VALUES ('aud_long_name', ?, 'admin', 'ui', 'control-plane-proposal.dismissed', 'cpp_20261228120409_3588922615081dce')`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	sweep(t, shared.w, pages, len(pages)/3, shared.admin, shared.viewer)
}

// TestEveryPageCommunity is the same on the Community program, whose sign-in,
// roles and navigation are its own. In the Community tree TestEveryPage is it.
func TestEveryPageCommunity(t *testing.T) {
	if !testbed.HasEnterprise() {
		t.Skip("the shared daemon is the Community one: TestEveryPage")
	}
	example(t) // the addresses hold ids of the shared example; replaced below
	pages := pagesOfTheConsole(t)
	w := testbed.Start(t, testbed.Options{})
	x := w.Seed(t)
	var execution string
	if err := w.DB(t).QueryRow("SELECT id FROM executions WHERE task_id = ?", x.TaskDone).Scan(&execution); err != nil {
		t.Fatal(err)
	}
	ids := strings.NewReplacer(shared.x.TaskDone, x.TaskDone, shared.x.TaskFailed, x.TaskFailed, shared.x.TaskAsking, x.TaskAsking,
		shared.x.TaskApproval, x.TaskApproval, shared.execution, execution, shared.x.MissionActive, x.MissionActive,
		shared.x.MissionAsking, x.MissionAsking, shared.x.MissionAsleep, x.MissionAsleep, shared.x.MissionPaused, x.MissionPaused,
		shared.x.MissionEnded, x.MissionEnded)
	for i := range pages {
		pages[i] = ids.Replace(pages[i])
	}
	sweep(t, w, pages, len(pages)/3, w.SignIn(t, testbed.Administrator), w.SignIn(t, testbed.Viewer, testbed.Shop))
}

// TestEveryPageOfAnEmptyInstallation is what the first administrator sees:
// no project, no task, nothing spent.
func TestEveryPageOfAnEmptyInstallation(t *testing.T) {
	w := testbed.Start(t, testbed.Options{Empty: true})
	patterns, pieces := consoleRoutes(t)
	var pages []string
	for _, p := range patterns {
		if _, no := notAPage[p]; !no && (p == "/" || !strings.HasSuffix(p, "/")) {
			pages = append(pages, strings.TrimSuffix("/ui"+p, "/"))
		}
	}
	for _, p := range pieces {
		piece, admin := strings.CutPrefix(p, "adminRouter ")
		if _, no := notAPage[p]; !no && admin && !strings.HasSuffix(piece, "/") {
			pages = append(pages, "/ui/admin"+piece)
		}
	}
	sweep(t, w, pages, len(pages)/2, w.SignIn(t, testbed.Administrator))
}

// needsNumbers is the number at "Needs you" on the rail and on the phone's
// bar, "none" where the bar carries none; empty on a page without the bar.
const needsNumbers = `[...document.querySelectorAll('nav.nav-rail, [data-phone-bar]')].map(n => n.querySelector('.rail-badge')?.textContent.trim() || 'none')`

// partOfAPage is a link to another part of a page that has an address: a
// mission's Talk is at ?tab=talk, which no route says (#1479 was there).
var partOfAPage = regexp.MustCompile(`^/ui/[^?]+\?(tab|section)=[a-z_-]+$`)

// sweep opens the pages and their parts as each person on both screens and
// follows every link. A page may refuse a person; that no link leads there is checked too.
func sweep(t *testing.T, w *testbed.World, pages []string, atLeast int, people ...*testbed.Person) {
	for _, p := range people {
		for _, width := range []int{desktop, phone} {
			t.Run(fmt.Sprintf("%s-%d", p.Role, width), func(t *testing.T) {
				t.Parallel()
				links := map[string]string{} // address -> the first page with it
				b := open(t, w, p, width)
				opened, bars := 0, 0
				b.visit("/ui/inbox")
				needs := strings.Join(js[[]string](b, needsNumbers), " ")
				var refused []string
				all := slices.Clone(pages)
				for i := 0; i < len(all); i++ {
					path := all[i]
					if status, _ := w.Get(t, p, path); status >= 400 && status < 500 {
						refused = append(refused, fmt.Sprintf("%s %d", path, status))
						continue
					}
					opened++
					b.visit(path)
					b.clean(path)
					for _, f := range js[[]string](b, checkPage) {
						t.Errorf("%s (%d px): %s", path, width, f)
					}
					if width == phone {
						for _, f := range b.phoneFaults(path) {
							t.Error(f)
						}
					}
					// GitHub #1421: only the inbox and Home had the number.
					if got := js[[]string](b, needsNumbers); len(got) > 0 {
						bars++
						if strings.Join(got, " ") != needs {
							t.Errorf("%s (%d px): the bar says %v at Needs you, the inbox says %s", path, width, got, needs)
						}
					}
					for _, l := range js[[]string](b, linksOfPage) {
						if links[l] == "" {
							links[l] = path
							if partOfAPage.MatchString(l) {
								all = append(all, l)
							}
						}
					}
				}
				for l, from := range links {
					if status, _ := w.Get(t, p, l); status >= 400 {
						t.Errorf("%s: the link to %s answers HTTP %d", from, l, status)
					}
				}
				// Below the menu, and hidden until the page's script finds an administrator.
				project := "/ui/projects/" + testbed.Shop
				if l := project + "/mcp-tools"; p.Role == testbed.Administrator && contains(pages, project) && links[l] == "" {
					t.Errorf("no page shows an administrator the link to %s", l)
				}
				t.Logf("%d pages carry the bar, with %q at Needs you", bars, needs)
				if bars < opened/2 {
					t.Errorf("only %d of %d pages carry the bar", bars, opened)
				}
				t.Logf("opened %d of %d pages, %d of them parts, followed %d links; refused: %s", opened, len(all), len(all)-len(pages), len(links), strings.Join(refused, ", "))
				if opened < atLeast {
					t.Errorf("opened only %d of %d pages", opened, len(pages))
				}
				if p.Role == testbed.Administrator && w == shared.w && len(refused) > 0 {
					t.Errorf("an administrator is refused %s", strings.Join(refused, ", "))
				}
			})
		}
	}
}
