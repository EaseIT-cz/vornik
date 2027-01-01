package ui

// GitHub #1479, found at production (the operator's iPhone, 2026-12-26): in a
// mission's Talk view the last words and the send button lay under the phone's
// bottom bar. Regression test at: integration (headless Chromium over the real
// console handler, with a notched phone's insets). Lower because: there is no
// device lane.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/persistence"
)

type talkGeo struct {
	Send, Box, Last, Top, Bar, VH, VW, SW, Tabs, SendW, SendH float64
	BarShown, User, Reply, Ask                                bool
}

const talkGeoJS = `(() => { const q = s => document.querySelector(s), r = e => e.getBoundingClientRect(), form = q('form[action$="/say"]');
	const send = r(form.querySelector('button[type="submit"]')), words = [...document.querySelectorAll('.ml-scroll .ml-text')].filter(e => e.checkVisibility()), bar = q('[data-phone-bar]');
	return JSON.stringify({Send: send.bottom, SendW: send.width, SendH: send.height, Box: r(q('#answer-text')).bottom, Top: r(form).top,
		Last: Math.max(...words.map(e => r(e).bottom)), Bar: r(bar).top, BarShown: getComputedStyle(bar).display !== 'none',
		VH: innerHeight, VW: innerWidth, SW: document.documentElement.scrollWidth, Tabs: r(q('.ml-tabs')).top,
		User: !!q('#ml-says .chat-user'), Reply: !!q('#ml-says .chat-assistant > .chat-md'), Ask: !!form.querySelector('.chat-composer .chat-send')}); })()`

func TestMissionTalk1479_OnAPhoneLikeAsk(t *testing.T) {
	chrome := findHeadlessChrome(t)
	l := newLineRig(t, gardenYAML)
	talk := func(goal string, n int, question string) *persistence.Mission {
		m := l.mission("garden", goal, nil)
		var said []persistence.MissionMessage
		for i := range n {
			said = append(said,
				persistence.MissionMessage{Kind: persistence.MissionMessageOperator, Content: fmt.Sprintf("Order number %d: look at the roses again, and at the hedge behind them.", i), CreatedAt: l.now},
				persistence.MissionMessage{Kind: persistence.MissionMessageAssistant, Content: fmt.Sprintf("Answer number %d. The roses are cut and the hedge comes next, when the rain stops for a while.", i), CreatedAt: l.now})
		}
		l.asks(m, question, said...)
		return m
	}
	long := talk("Keep the roses in order.", 8, "Which hedge shall I cut first, the one at the road or the one at the shed?")
	short := l.mission("garden", "Keep the pond clean.", nil)
	ts := httptest.NewServer(http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = sessionContext1295(t, r, admin794)
		l.srv.Handler().ServeHTTP(w, r.WithContext(admin.ContextWithAdmin(r.Context(), "session:admin")))
	})))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	require.NoError(t, page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 664, "deviceScaleFactor": 2, "mobile": true}, nil))
	require.NoError(t, page.b.call(page.session, "Emulation.setSafeAreaInsetsOverride", map[string]any{"insets": map[string]any{"top": 47, "bottom": 34}}, nil))
	geo := func(js string) (g talkGeo) {
		t.Helper()
		var ok string
		require.NoError(t, page.eval(`(() => { `+js+`; return 'ok'; })()`, &ok))
		time.Sleep(100 * time.Millisecond)
		page.evalJSON(t, talkGeoJS, &g)
		return g
	}

	page.navigate(t, ts.URL+"/ui"+missionPath(long)+"?tab=talk")
	g := geo(``)
	assert.LessOrEqual(t, g.Last, g.Top+0.5, "the page opens at the newest words, above the box")
	assert.True(t, g.User && g.Reply && g.Ask, "the words and the box are those of the Ask page: %+v", g)
	assert.InDelta(t, g.SendW, g.SendH, 0.5, "a round button")
	assert.GreaterOrEqual(t, g.SendH, 43.5)
	page.shot(t, "talk-phone")
	for _, y := range []string{"0", "150", "1e6"} {
		g = geo(`scrollTo({top: ` + y + `, behavior: 'instant'})`)
		assert.LessOrEqual(t, g.Send, g.Bar+0.5, "scrolled to %s: the send button is under the bottom bar", y)
		assert.LessOrEqual(t, g.Box, g.Bar+0.5, "scrolled to %s: the box is under the bottom bar", y)
		assert.LessOrEqual(t, g.SW, g.VW+1, "wider than the phone")
	}
	assert.LessOrEqual(t, g.Last, g.Top+0.5, "at the end the last words stand above the box")
	assert.GreaterOrEqual(t, g.Tabs, 46.5, "Jobs and Talk stay clear of the clock and the battery")
	g = geo(`document.querySelector('#answer-text').focus()`)
	page.shot(t, "talk-phone-focus")
	var ring string
	require.NoError(t, page.eval(`getComputedStyle(document.querySelector('#answer-text')).outlineStyle`, &ring))
	assert.Equal(t, "none", ring, "the box shows the focus, not a frame inside it")
	assert.False(t, g.BarShown, "the keyboard gets the bar's room")
	assert.LessOrEqual(t, g.Send, g.VH+0.5)
	assert.Greater(t, g.Send, g.VH-40)

	page.navigate(t, ts.URL+"/ui"+missionPath(short)+"?tab=talk")
	g = geo(``)
	page.shot(t, "talk-phone-empty")
	assert.LessOrEqual(t, g.Send, g.Bar+0.5)
	assert.Greater(t, g.Send, g.Bar-40, "with few words the box still stands at the bottom")

	// From the jobs, one tap leads to the newest words.
	page.navigate(t, ts.URL+"/ui"+missionPath(long))
	g = geo(`document.querySelector('.ml-tabs a[data-part="talk"]').click()`)
	assert.LessOrEqual(t, g.Last, g.Top+0.5)
	assert.LessOrEqual(t, g.Send, g.Bar+0.5)
}

// Enter sends since #1479. A second Enter, or a key held down, while the first
// request was on its way sent the words twice, and the mission took both as
// instructions. Found at: review, 2026-12-26.
func TestMissionTalk1479_EnterSendsOnce(t *testing.T) {
	chrome := findHeadlessChrome(t)
	l := newLineRig(t, gardenYAML)
	m := l.mission("garden", "Keep the pond clean.", nil)
	var posts atomic.Int32
	ts := httptest.NewServer(http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
			time.Sleep(500 * time.Millisecond)
		}
		r = sessionContext1295(t, r, admin794)
		l.srv.Handler().ServeHTTP(w, r.WithContext(admin.ContextWithAdmin(r.Context(), "session:admin")))
	})))
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	page.navigate(t, ts.URL+"/ui"+missionPath(m)+"?tab=talk")
	var ok string
	require.NoError(t, page.eval(`(() => { const box = document.querySelector('#answer-text'); box.value = 'Buy one pump.';
		const real = window.matchMedia; window.matchMedia = q => q === '(pointer: fine)' ? {matches: true} : real.call(window, q); // headless has no mouse
		const enter = () => box.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', bubbles: true, cancelable: true}));
		enter(); setTimeout(enter, 150); setTimeout(enter, 300); return 'ok'; })()`, &ok))
	time.Sleep(1500 * time.Millisecond)
	assert.EqualValues(t, 1, posts.Load(), "the words went to the mission more than once")
}
