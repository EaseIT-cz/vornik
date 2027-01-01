//go:build e2e_ui

// Package ui drives the console in a real browser against the daemon of
// test/e2e/testbed (testing design 19, §18.3; GitHub #1381): every page in
// pages_test.go, what a customer does in one file for each surface
// (journeys_test.go says how to write one).
package ui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"

	"vornik.io/vornik/internal/testutil/testenv"
	"vornik.io/vornik/test/e2e/testbed"
)

// browserImage is Chromium's headless shell and nothing else (BSD licence,
// built by the chromedp project). The digest pins the bytes: podman refuses
// anything else, wherever it comes from. To move it: `skopeo inspect
// docker://docker.io/chromedp/headless-shell:stable`.
const browserImage = "docker.io/chromedp/headless-shell@sha256:4e0b5aa7371da0f37d5aec4287254ee074753ad220a25206332a11459ae2e0b0"

// The two screens every page is opened on.
const (
	desktop = 1280
	phone   = 390
)

// oneBrowser is the browser of this test run.
var oneBrowser struct {
	ctx  context.Context
	stop func()
}

// startBrowser starts it: the pinned image through podman, or the program
// VORNIK_E2E_CHROME names on a host without podman.
func startBrowser() error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	flags := []string{"--no-sandbox", "--disable-gpu", "--no-proxy-server", "--remote-debugging-address=127.0.0.1",
		fmt.Sprintf("--remote-debugging-port=%d", port)}
	name := fmt.Sprintf("vornik-e2e-ui-%d", os.Getpid())
	var cmd *exec.Cmd
	profile := ""
	if program := os.Getenv("VORNIK_E2E_CHROME"); program != "" {
		if profile, err = os.MkdirTemp("", "vornik-e2e-ui-*"); err != nil {
			return err
		}
		cmd = exec.Command(program, append(flags, "--headless", "--user-data-dir="+profile, "about:blank")...)
	} else {
		cmd = exec.Command("podman", append([]string{"run", "--rm", "--name", name, "--network", "host", "--shm-size", "1g",
			"--entrypoint", "/headless-shell/headless-shell", browserImage}, flags...)...)
	}
	cmd.Env = testenv.Clean()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	kill := func() {
		if profile == "" {
			rm := exec.Command("podman", "rm", "--force", "--time", "0", name)
			rm.Env = testenv.Clean()
			_ = rm.Run()
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
		if profile != "" {
			_ = os.RemoveAll(profile)
		}
	}
	address := fmt.Sprintf("http://127.0.0.1:%d", port)
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(100 * time.Millisecond) { // the first run pulls the image
		if resp, err := http.Get(address + "/json/version"); err == nil {
			_ = resp.Body.Close()
			break
		}
		select {
		case <-exited:
			return fmt.Errorf("the browser ended before it answered:\n%s", out.String())
		default:
		}
		if time.Now().After(deadline) {
			kill()
			return fmt.Errorf("the browser did not answer in 5 minutes:\n%s", out.String())
		}
	}
	alloc, cancelAlloc := remote.NewAllocator(context.Background(), fmt.Sprintf("ws://127.0.0.1:%d/", port))
	ctx, cancel := chromedp.NewContext(alloc)
	oneBrowser.ctx, oneBrowser.stop = ctx, func() { cancel(); cancelAlloc(); kill() }
	if err := chromedp.Do(ctx); err != nil {
		oneBrowser.stop()
		return err
	}
	return nil
}

// tab is one browser window of its own: its cookies are nobody else's.
type tab struct {
	t      testing.TB
	w      *testbed.World
	person *testbed.Person
	ctx    context.Context
	base   string
	width  int

	mu       sync.Mutex
	problems []string
	inFlight map[network.RequestID]request
	newest   map[cdp.FrameID]cdp.LoaderID // the page of each frame that was asked for last
	expected []*regexp.Regexp
	steps    []string
}

// request is one that the browser has not finished, with the page that asked.
type request struct {
	url    string
	frame  cdp.FrameID
	loader cdp.LoaderID
}

// open makes a window signed in as p (nil: nobody).
func open(t testing.TB, w *testbed.World, p *testbed.Person, width int) *tab {
	t.Helper()
	ctx, cancel := chromedp.NewContext(oneBrowser.ctx, chromedp.WithNewBrowserContext())
	b := &tab{t: t, w: w, person: p, ctx: ctx, base: w.URL, width: width, inFlight: map[network.RequestID]request{}, newest: map[cdp.FrameID]cdp.LoaderID{}}
	t.Cleanup(func() {
		if t.Failed() {
			b.keepEvidence()
		}
		cancel()
	})
	var cookies []*network.CookieParam
	if p != nil {
		for _, c := range p.Cookies {
			cookies = append(cookies, &network.CookieParam{Name: c.Name, Value: c.Value, URL: w.URL, Path: "/", HTTPOnly: c.HttpOnly})
		}
	}
	err := errors.Join(chromedp.Listen(ctx, b.watch),
		call(ctx, network.Enable, network.EnableParams{}),
		call(ctx, log.Enable, cdp.Empty{}),
		call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: int64(width), Height: 900, DeviceScaleFactor: 1, Mobile: width == phone}),
		call(ctx, network.SetCookies, network.SetCookiesParams{Cookies: cookies}))
	if err != nil {
		t.Fatalf("open a window: %v", err)
	}
	if width == phone {
		b.hold(holds[0])
	}
	return b
}

// call sends one protocol command whose answer does not matter.
func call[P, R any](ctx context.Context, command cdp.Command[P, R], params P) error {
	_, err := chromedp.Call(ctx, command, params)
	return err
}

func (b *tab) problem(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := fmt.Sprintf(format, args...)
	for _, re := range b.expected {
		if re.MatchString(text) {
			return
		}
	}
	for _, p := range b.problems {
		if p == text {
			return
		}
	}
	b.problems = append(b.problems, text)
}

// watch collects what a customer would call broken.
func (b *tab) watch(ev any) {
	switch ev := ev.(type) {
	case *runtime.EventExceptionThrown:
		b.problem("script error: %s", exceptionText(ev.ExceptionDetails))
	case *runtime.EventConsoleAPICalled:
		if ev.Type == runtime.ConsoleAPICalledTypeError {
			var parts []string
			for _, a := range ev.Args {
				parts = append(parts, strings.Trim(string(a.Value), `"`)+a.Description)
			}
			b.problem("console error: %s", strings.Join(parts, " "))
		}
	case *log.EventEntryAdded: // a refusal by the content policy arrives here
		if ev.Entry.Level == log.EntryLevelError && ev.Entry.Source != log.EntrySourceNetwork {
			b.problem("%s error: %s", ev.Entry.Source, ev.Entry.Text)
		}
	case *network.EventRequestWillBeSent:
		if ev.Type != network.ResourceTypeEventSource {
			b.mu.Lock()
			if ev.Type == network.ResourceTypeDocument {
				b.newest[ev.FrameID] = ev.LoaderID
			}
			b.inFlight[ev.RequestID] = request{url: ev.Request.URL, frame: ev.FrameID, loader: ev.LoaderID}
			b.mu.Unlock()
		}
	case *network.EventResponseReceived:
		if ev.Response.Status >= 400 {
			b.problem("HTTP %d: %s", ev.Response.Status, strings.TrimPrefix(ev.Response.URL, b.base))
		}
		if strings.HasPrefix(ev.Response.MimeType, "text/event-stream") {
			b.done(ev.RequestID)
		}
	case *network.EventLoadingFinished:
		b.done(ev.RequestID)
	case *network.EventLoadingFailed:
		b.mu.Lock()
		address := b.inFlight[ev.RequestID].url
		b.mu.Unlock()
		b.done(ev.RequestID)
		if !ev.Canceled {
			b.problem("not loaded: %s: %s %s", strings.TrimPrefix(address, b.base), ev.ErrorText, ev.BlockedReason)
		}
	case *page.EventJavascriptDialogOpening: // "Are you sure?": yes
		go func() { _ = call(b.ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: true}) }()
	}
}

func exceptionText(d *runtime.ExceptionDetails) string {
	if d.Exception != nil && d.Exception.Description != "" {
		return d.Text + " " + d.Exception.Description
	}
	return fmt.Sprintf("%s at %s:%d", d.Text, d.URL, d.LineNumber)
}

func (b *tab) done(id network.RequestID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.inFlight, id)
}

func (b *tab) waiting() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	// A new page ends what the page before it asked for, and the browser does not
	// always say so (2026-12-26: a visit straight after a click waited 30 s for a
	// font or for the click's page, in 1 of 4 runs).
	for _, r := range b.inFlight {
		if r.loader == b.newest[r.frame] {
			return "still loading " + r.url
		}
	}
	return ""
}

func (b *tab) run(what string, actions ...chromedp.Action[chromedp.Void]) {
	b.t.Helper()
	b.steps = append(b.steps, time.Now().Format("15:04:05.000 ")+what)
	ctx, cancel := context.WithTimeout(b.ctx, 30*time.Second)
	defer cancel()
	if err := chromedp.Do(ctx, actions...); err != nil {
		b.t.Fatalf("%s: %v; the page is %s", what, err, b.where())
	}
}

func (b *tab) where() string {
	ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
	defer cancel()
	at, _ := chromedp.Run(ctx, chromedp.Location())
	return strings.TrimPrefix(at, b.base)
}

// onEvents makes the pages opened after it live on the daemon's events alone:
// every timer of 5 seconds or more is off, so what a page shows did not come
// from a reserve poll. listening waits for the connection.
func (b *tab) onEvents() {
	b.t.Helper()
	err := call(b.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
for (const f of ['setTimeout', 'setInterval']) { const real = window[f]; window[f] = (g, ms, ...a) => ms >= 5000 ? 0 : real(g, ms, ...a) }
window.listening = 0;
window.EventSource = class extends EventSource { constructor(...a) { super(...a); this.addEventListener('open', () => window.listening++) } }`})
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *tab) listening() {
	b.t.Helper()
	testbed.Until(b.t, "the page's event connection", 15*time.Second, func() string {
		if js[int](b, "window.listening") == 0 {
			return "none is open"
		}
		return ""
	})
}

// visit opens an address of the console and waits until it has loaded.
func (b *tab) visit(path string) {
	b.t.Helper()
	b.run("open "+path, chromedp.Navigate(b.base+path))
	b.settle()
}

// settle waits until the page has loaded and asks for nothing more.
func (b *tab) settle() {
	b.t.Helper()
	testbed.Until(b.t, "the page to settle", 30*time.Second, func() string {
		ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
		defer cancel()
		// Two frames: what the load event started has then been asked for.
		state, err := chromedp.Run(ctx, chromedp.Evaluate[string](
			`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(document.readyState))))`, chromedp.EvalAwaitPromise))
		if err != nil {
			return err.Error() // the page is being replaced
		}
		if state != "complete" {
			return state
		}
		return b.waiting()
	})
}

// js evaluates an expression in the page.
func js[T any](b *tab, expression string) T {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.ctx, 30*time.Second)
	defer cancel()
	v, err := chromedp.Run(ctx, chromedp.Evaluate[T](expression))
	if err != nil {
		b.t.Fatalf("evaluate %.80s: %v; the page is %s", expression, err, b.where())
	}
	return v
}

// sees waits until the page shows a text; case does not count, because
// styles change it.
func (b *tab) sees(want string) {
	b.t.Helper()
	testbed.Until(b.t, "the page to show "+want, 60*time.Second, func() string {
		ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
		defer cancel()
		s, err := chromedp.Run(ctx, chromedp.Evaluate[string](`document.body.innerText`)) // what a reader sees
		if err != nil {
			return err.Error()
		}
		if strings.Contains(strings.ToLower(s), strings.ToLower(want)) {
			return ""
		}
		return b.where() + ": " + s[:min(len(s), 1500)]
	})
}

// click clicks what a person sees and can reach: visible, scrolled to, with
// the mouse. The selector is CSS, or XPath when it starts with "//".
func (b *tab) click(selector string) {
	b.t.Helper()
	b.inReach(selector)
	if strings.HasPrefix(selector, "//") {
		b.run("click "+selector, chromedp.Click(chromedp.Search(selector), chromedp.NodeVisible))
		return
	}
	b.run("click "+selector, chromedp.Click(chromedp.CSS(selector), chromedp.NodeVisible))
}

// inReach scrolls to an element and waits until nothing lies over it. The
// mouse hits whatever is on top: on the phone's width a click meant for an
// answer once pressed Pause in the bar that stays at the top.
func (b *tab) inReach(selector string) {
	b.t.Helper()
	testbed.Until(b.t, selector+" to be in reach", 15*time.Second, func() string {
		return js[string](b, fmt.Sprintf(`((s) => {
  const e = s.startsWith('//') ? document.evaluate(s, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue : document.querySelector(s);
  if (!e) return 'not on the page';
  e.scrollIntoView({block: 'center', behavior: 'instant'});
  const r = e.getBoundingClientRect();
  if (!r.width || !r.height) return 'not visible';
  const top = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
  if (top && (e.contains(top) || top.contains(e) || [...(e.labels || [])].some(l => l.contains(top)))) return '';
  return 'covered by ' + (top ? top.outerHTML.slice(0, 120) : 'the edge of the window');
})(%q)`, selector))
	})
}

// fill replaces a field's text by typing. The selector is CSS.
func (b *tab) fill(selector, text string) {
	b.t.Helper()
	b.inReach(selector)
	field := chromedp.CSS(selector)
	b.run("type into "+selector, chromedp.Click(field, chromedp.NodeVisible), chromedp.SetValue(field, ""), chromedp.SendKeys(field, text))
}

// expect accepts problems that match, for a step whose purpose is a refusal.
func (b *tab) expect(pattern string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expected = append(b.expected, regexp.MustCompile(pattern))
}

// clean reports every problem seen so far, and forgets them.
func (b *tab) clean(what string) {
	b.t.Helper()
	b.mu.Lock()
	found := b.problems
	b.problems = nil
	b.mu.Unlock()
	for _, p := range found {
		b.t.Errorf("%s (%d px): %s", what, b.width, p)
	}
}

// keepEvidence leaves the picture, the page and the steps of a failed test
// where VORNIK_E2E_KEEP says.
func (b *tab) keepEvidence() {
	dir := os.Getenv("VORNIK_E2E_KEEP")
	if dir == "" {
		return
	}
	name := regexp.MustCompile(`[^A-Za-z0-9_-]+`).ReplaceAllString(b.t.Name(), "-") + fmt.Sprintf("-%d", b.width)
	ctx, cancel := context.WithTimeout(b.ctx, 20*time.Second)
	defer cancel()
	picture, err := chromedp.Run(ctx, chromedp.FullScreenshot(90))
	if err != nil {
		b.steps = append(b.steps, "no picture: "+err.Error())
	}
	html, err := chromedp.Run(ctx, chromedp.OuterHTML(chromedp.CSS("html")))
	if err != nil {
		html = err.Error()
	}
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, name+".jpg"), picture, 0o600)
	_ = os.WriteFile(filepath.Join(dir, name+".html"), []byte(html), 0o600)
	_ = os.WriteFile(filepath.Join(dir, name+".steps.txt"), []byte(strings.Join(b.steps, "\n")+"\nat "+b.where()+"\n"), 0o600)
}

// cookies is what the browser holds for the console.
func (b *tab) cookies() (out []*http.Cookie) {
	b.t.Helper()
	got, err := chromedp.Call(b.ctx, network.GetCookies, network.GetCookiesParams{URLs: []string{b.base}})
	if err != nil {
		b.t.Fatal(err)
	}
	for _, c := range got.Cookies {
		out = append(out, &http.Cookie{Name: c.Name, Value: c.Value})
	}
	return out
}
