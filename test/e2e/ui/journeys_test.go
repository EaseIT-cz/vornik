//go:build e2e_ui

package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/chromedp"

	"vornik.io/vornik/test/e2e/testbed"
)

// What a customer does, with the mouse and the keyboard, one file for each
// group of scripts/ui-test-groups.tsv; a test's name starts with its group's.
// Each journey makes its own task, mission or key on the shared daemon, checks
// what the daemon then has, not only what the page says, and ends with a clean
// window: no script error, no refused resource, no server error on the way.
// How each one was seen to fail is in the testing design 19, §18.5.
//
//	func TestProjectsRenameATask(t *testing.T) {
//		b := journey(t, testbed.Viewer, phone, testbed.Script{Marker: "Paint the door", Final: testbed.Answer("Painted.")})
//		id := b.w.CreateTask(t, testbed.Shop, "Paint the door.", "")
//		b.visit("/ui/tasks/" + id)
//		b.fill("#title", "The green door")
//		b.click(in("/ui/tasks/" + id + "/rename"))
//		b.sees("The green door")
//	}

// journey opens a window for a new person of the shop and checks at the end
// that nothing broke on the way. The scripts are what the model answers in it.
func journey(t *testing.T, role string, width int, scripts ...testbed.Script) *tab {
	t.Helper()
	w := console(t)
	w.Model.AddScripts(scripts...)
	b := open(t, w, w.SignIn(t, role, testbed.Shop), width)
	t.Cleanup(func() { b.clean("on the way") })
	return b
}

// in is the button that sends the form with this action, and no other.
func in(action string) string {
	return fmt.Sprintf(`form[action=%q] button[type=submit]`, action)
}

// key answers the browser's own password window, which is no part of the page.
func (b *tab) key(secret string) {
	b.t.Helper()
	err := chromedp.Listen(b.ctx, func(ev any) {
		switch ev := ev.(type) {
		case *fetch.EventRequestPaused:
			go func() {
				_ = call(b.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
			}()
		case *fetch.EventAuthRequired:
			go func() {
				_ = call(b.ctx, fetch.ContinueWithAuth, fetch.ContinueWithAuthParams{RequestID: ev.RequestID,
					AuthChallengeResponse: &fetch.AuthChallengeResponse{Response: "ProvideCredentials", Username: "me", Password: secret}})
			}()
		}
	})
	if err != nil {
		b.t.Fatal(err)
	}
	yes := true
	if err := call(b.ctx, fetch.Enable, fetch.EnableParams{HandleAuthRequests: &yes}); err != nil {
		b.t.Fatal(err)
	}
}

// reaches waits until the window is at an address that starts so.
func (b *tab) reaches(path string) {
	b.t.Helper()
	testbed.Until(b.t, "the window to reach "+path, 30*time.Second, func() string {
		at := b.where()
		if strings.HasPrefix(at, path) && (path == "/ui/login" || !strings.HasPrefix(at, "/ui/login")) {
			return ""
		}
		return at
	})
	b.settle()
}

// choose picks an option of a list by its value, with its change event.
func (b *tab) choose(selector, value string) {
	b.t.Helper()
	b.steps = append(b.steps, "choose "+value+" in "+selector)
	if !js[bool](b, fmt.Sprintf(`(() => { const s = document.querySelector(%q); s.value = %q;
		s.dispatchEvent(new Event('change', {bubbles: true})); return s.value === %q })()`, selector, value, value)) {
		b.t.Fatalf("%s does not offer %q; it has %v", selector, value,
			js[[]string](b, fmt.Sprintf(`[...document.querySelector(%q).options].map(o => o.value)`, selector)))
	}
}

// unfold opens every closed section around an element, as a reader would.
func (b *tab) unfold(selector string) {
	b.t.Helper()
	b.steps = append(b.steps, "unfold "+selector)
	if !js[bool](b, fmt.Sprintf(`(() => { let e = document.querySelector(%q); if (!e) return false;
		for (e = e.parentElement; e; e = e.parentElement) if (e.tagName === 'DETAILS' && !e.open) e.querySelector(':scope > summary').click();
		return true })()`, selector)) {
		b.t.Fatalf("no %s on %s", selector, b.where())
	}
}
