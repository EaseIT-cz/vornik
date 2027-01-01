//go:build e2e_ui

package ui

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"vornik.io/vornik/test/e2e/testbed"
)

// A ready-made mission from its questions to its end.
func TestMissionsFromStartToEnd(t *testing.T) {
	const goal = "Get the workshop ready for spring"
	b := journey(t, testbed.Administrator, desktop, testbed.Script{Marker: goal, Final: "The mission heard you."})
	b.visit("/ui/missions/new?project=" + testbed.Shop)
	b.click(`main a[href*="from=follow-goal"]`)
	b.settle()
	b.fill("#answer_goal", goal+" by the first of March.")
	b.fill("#answer_start", "The benches are full, and I have one day a week.")
	b.click(`button[name=do][value=fill]`)
	b.settle()
	if charter := js[string](b, `document.querySelector('#charter').value`); !strings.Contains(charter, goal) {
		t.Fatalf("the instructions do not have the goal in them: %s", charter)
	}
	b.click(`button[name=do][value=start]`)
	b.reaches("/ui/missions/" + testbed.Shop + "/")
	at, _, _ := strings.Cut(b.where(), "?")
	id := at[strings.LastIndex(at, "/")+1:]
	mission := func(what string, ok func(testbed.Mission) bool) {
		t.Helper()
		b.steps = append(b.steps, "wait until the mission is "+what)
		b.w.WaitMission(t, testbed.Shop, id, ok)
	}
	mission("through its first turn", func(m testbed.Mission) bool { return m.Turn > 0 && !m.Running })

	b.visit(at)
	b.fill("#answer-text", "Start with the tool wall.")
	b.click(in(at + "/say"))
	b.settle()
	b.sees("Start with the tool wall.")
	testbed.Until(t, "the model to read what was said", time.Minute, func() string {
		for _, turn := range b.w.Model.FirstTurns() {
			if strings.Contains(turn, "Start with the tool wall.") {
				return ""
			}
		}
		return "not in any turn"
	})
	b.visit(at)
	b.click(in(at + "/pause"))
	mission("paused", func(m testbed.Mission) bool { return m.Status == "PAUSED" })
	b.visit(at)
	// What was said shows at once, and its mark says when the mission has read
	// it, without a reload (GitHub #1596).
	b.fill("#answer-text", "Leave the paint for last.")
	b.click(in(at + "/say"))
	b.settle()
	b.sees("Leave the paint for last.")
	b.sees("Sent, not read yet")
	b.click(in(at + "/resume"))
	mission("resumed", func(m testbed.Mission) bool { return m.Status != "PAUSED" })
	b.settle()
	testbed.Until(t, "the mark to say that it was read", time.Minute, func() string {
		return js[string](b, `[...document.querySelectorAll('#ml-says .ml-say--mine')].find(e => e.textContent.includes('Leave the paint for last.'))?.querySelector('[data-mark]')?.dataset.mark === 'read' ? '' : 'not marked as read'`)
	})
	b.visit(at)
	b.click(`a[data-on-click="mission-settings"]`)
	b.unfold(in(at + "/stop"))
	b.click(in(at + "/stop"))
	mission("ended", func(m testbed.Mission) bool { return m.Status == "STOPPED" })
	b.visit(at)
	if js[int](b, fmt.Sprintf(`document.querySelectorAll('form[action=%q]').length`, at+"/resume")) != 0 {
		t.Error("an ended mission offers to resume")
	}
}

func TestMissionsChangeLimits(t *testing.T) {
	b := journey(t, testbed.Administrator, desktop)
	id := b.w.StartMission(t, testbed.Shop, "Count the visitors of the shop.")
	b.visit("/ui/missions/" + testbed.Shop + "/" + id)
	b.click(`a[data-on-click="mission-settings"]`)
	b.unfold("#r-tokens")
	b.fill("#r-tokens", "3")
	b.click(`//form[.//input[@id="r-tokens"]]//button[@type="submit"]`)
	b.w.WaitMission(t, testbed.Shop, id, func(m testbed.Mission) bool { return m.DailyTokenLimit == 3_000_000 })
	b.settle()
	if got := js[string](b, `document.querySelector('#r-tokens').value`); got != "3" {
		t.Errorf("after saving the page shows %q million tokens, want 3", got)
	}
}

// textCutOff finds text that its box hides at the side without an ellipsis.
const textCutOff = `[...document.querySelectorAll('main *')].filter(e => {
  const s = getComputedStyle(e);
  return e.childElementCount === 0 && e.scrollWidth > e.clientWidth + 1 && s.overflowX === 'hidden' && s.whiteSpace !== 'nowrap';
}).map(e => e.textContent.trim())`

// needsBadge holds the count of Needs you to the upper right corner of its
// icon, inside the bar, and the actions of a failed job to one line each.
const needsBadge = `(() => {
  const out = [], seen = e => e.getClientRects().length > 0;
  const badges = [...document.querySelectorAll('.rail-badge')].filter(seen);
  if (badges.length !== 1) out.push(badges.length + ' badges');
  for (const e of badges) {
    const b = e.getBoundingClientRect(), i = e.parentElement.querySelector('svg').getBoundingClientRect(), bar = e.closest('nav').getBoundingClientRect();
    if (b.left < i.left + i.width / 2 || b.left > i.right || b.right < i.right || b.top > i.top || b.bottom < i.top || b.bottom > i.top + i.height * 0.6)
      out.push('the badge is not on the corner of its icon');
    if (b.top < bar.top || b.right > bar.right) out.push('the badge leaves the bar');
  }
  const acts = [...document.querySelectorAll('.v-acts')].map(a => [...a.querySelectorAll('a,button')]);
  if (!acts.length) out.push('no actions');
  for (const row of acts) {
    const line = e => { const r = document.createRange(); r.selectNodeContents(e); return new Set([...r.getClientRects()].map(c => Math.round(c.top))).size; };
    for (const e of row) if (line(e) !== 1) out.push(e.textContent.trim() + ' breaks');
    for (const e of row) {
      const r = document.createRange(); r.selectNodeContents(e);
      const t = r.getBoundingClientRect(), box = e.getBoundingClientRect(), left = t.left - box.left, right = box.right - t.right;
      if (left < 6 || right < 6) out.push(e.textContent.trim() + ' touches the edge of its button');
      if (Math.abs(left - right) > 3) out.push(e.textContent.trim() + ' is not in the middle of its button');
    }
    if (new Set(row.map(e => { const r = e.getBoundingClientRect(); return Math.round((r.top + r.bottom) / 2); })).size !== 1) out.push('the actions are not in one row');
  }
  return out;
})()`

// GitHub #1421: a mission whose model is gone and whose job lacks dependencies
// has the longest words these pages show. A long address in the texts must
// neither widen the page nor be cut off at its edge.
// The operator, 2026-12-28: the first press on Send did nothing, the second one
// sent. The bottom bar comes back when the box loses the focus, so on a phone
// the button moved away between the press and the release. The test presses as
// a finger does: where the button is, with the focus still in the box.
func TestMissionsSendTakesOnePress(t *testing.T) {
	w := testbed.Start(t, testbed.Options{})
	p := w.SignIn(t, testbed.Administrator, testbed.Shop)
	id := w.StartMission(t, testbed.Shop, "Oil the hinges.")
	for _, width := range []int{phone, desktop} {
		for _, page := range []string{"/ui/missions/" + testbed.Shop + "/" + id + "?tab=talk", "/ui/projects/" + testbed.Shop + "/chat"} {
			b := open(t, w, p, width)
			b.visit(page)
			words := fmt.Sprintf("The third hinge squeaks at %d.", width)
			b.fill("textarea[data-chat-input]", words)
			at := js[[]float64](b, `(() => { const r = document.querySelector('.chat-send').getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; })()`)
			b.run("press Send once", chromedp.MouseClickXY(at[0], at[1]))
			testbed.Until(t, fmt.Sprintf("one press to send (%s, %d px)", page, width), 10*time.Second, func() string {
				return js[string](b, fmt.Sprintf(`document.querySelector('textarea[data-chat-input]')?.value.includes(%q) ? 'the words are still in the box' : ''`, words))
			})
			b.settle()
			b.sees(words)
		}
	}
}

func TestMissionsHeldUpFitThePhone(t *testing.T) {
	const address = "https://shop.example/bells/front-door/0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const goal, job = "Keep the bells polished as in " + address, "Polish the front bell as in " + address
	gate := testbed.NewGate(t)
	w := testbed.Start(t, testbed.Options{Config: gate.BeforeTheModel})
	p := w.SignIn(t, testbed.Administrator, testbed.Shop)
	gate.Disturb(func(rw http.ResponseWriter, body string) bool {
		if strings.Contains(body, goal) {
			http.Error(rw, "gone", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	id := w.StartMission(t, testbed.Shop, goal+".")
	w.WaitMission(t, testbed.Shop, id, func(m testbed.Mission) bool { return m.FailedTurns > 0 && !m.Running })
	// Planted, not run: the scheduler never held it, so it cannot try it again.
	plant := func(task string, mission any) {
		t.Helper()
		if _, err := w.DB(t).Exec(`INSERT INTO tasks (id, project_id, mission_id, status, creation_source, attempt, max_attempts, payload,
		last_error, last_error_class, created_at, updated_at, failed_at) VALUES (?, ?, ?, 'FAILED', 'AUTONOMOUS', 1, 1, ?,
		'dependencies are missing', 'DEPENDENCIES_MISSING', ?5, ?5, ?5)`, task, testbed.Shop, mission,
			fmt.Sprintf(`{"context":{"prompt":%q}}`, job), time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")); err != nil {
			t.Fatal(err)
		}
	}
	plant("task_1421", id)
	const held, lacks = "Its model does not answer", "The project's dependencies are not installed"
	for _, width := range []int{phone, desktop} {
		b := open(t, w, p, width)
		for _, page := range []struct {
			path string
			says []string
		}{
			{"/ui/", []string{held, lacks}},
			{"/ui/missions", []string{held}},
			{"/ui/missions/" + testbed.Shop + "/" + id, []string{held, "Polish the front bell"}},
			{"/ui/missions/" + testbed.Shop + "/" + id + "?tab=talk", []string{held}},
			{"/ui/inbox", []string{lacks, "The mission itself is held up now"}},
		} {
			b.visit(page.path)
			for _, words := range page.says {
				b.sees(words)
			}
			for _, wrong := range js[[]string](b, checkPage) {
				t.Errorf("%s (%d px): %s", page.path, width, wrong)
			}
			for _, cut := range js[[]string](b, textCutOff) {
				t.Errorf("%s (%d px): cut off at the edge: %s", page.path, width, cut)
			}
		}
		b.clean("on the way")
	}
	for _, jobs := range []int{1, 12} {
		for n := 1; n < jobs; n++ {
			plant(fmt.Sprintf("task_1421_%d", n), nil) // of no mission: a later job of one takes the earlier one off the list
		}
		for _, width := range []int{phone, desktop} {
			b := open(t, w, p, width)
			for _, path := range []string{"/ui/", "/ui/inbox", "/ui/missions", "/ui/missions/" + testbed.Shop + "/" + id} {
				b.visit(path)
				if got := strings.Join(js[[]string](b, needsNumbers), " "); got != fmt.Sprintf("%d %d", jobs, jobs) {
					t.Errorf("%s: rail and phone bar say %q, want %d", path, got, jobs)
				}
				wrongs := js[[]string](b, checkPage)
				if !strings.HasPrefix(path, "/ui/missions") { // no row with actions there
					wrongs = append(wrongs, js[[]string](b, needsBadge)...)
				}
				for _, wrong := range wrongs {
					t.Errorf("%s (%d px, %d jobs): %s", path, width, jobs, wrong)
				}
			}
			b.clean("on the way")
		}
	}
}
