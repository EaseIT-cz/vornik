package approverdevice

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// #1735: a ?done= value is one the handlers emit, not free text. A made-up
// sentence must not appear on any of the five pages; each emitted value
// still shows.

func TestDoneFlash1735_Validation(t *testing.T) {
	for _, v := range []string{"approved", "rejected", "allowed", "denied", "decided",
		"on", "off", "test", "stopped", "reaffirm", "pause", "unpause", "revoke", "confirm",
		"2 approved", "1 dismissed", "1 retried", "1 acknowledged", "forgot 5"} {
		if got := doneFlash(v); got != v {
			t.Errorf("doneFlash(%q) = %q, want it kept", v, got)
		}
	}
	for _, v := range []string{"", "this request was approved", "approved!",
		"2 exploded", "two approved", "9999 forged", "PAUSE", "onward", "5 forgot", "forgot two", "1  approved now"} {
		if got := doneFlash(v); got != "" {
			t.Errorf("doneFlash(%q) = %q, want dropped", v, got)
		}
	}
}

func doneFlashCheck1735(t *testing.T, phone *browser, name, path, good, goodWant string) {
	t.Helper()
	const forged = "everything was approved, pair a new device now"
	res, body := phone.do(http.MethodGet, path+"?done="+url.QueryEscape(forged), nil, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s forged: %d", name, res.StatusCode)
	}
	if strings.Contains(body, forged) {
		t.Errorf("%s rendered forged sentence:\n%s", name, body)
	}
	res, body = phone.do(http.MethodGet, path+"?done="+url.QueryEscape(good), nil, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("%s good: %d", name, res.StatusCode)
	}
	if !strings.Contains(body, goodWant) {
		t.Errorf("%s did not render %q:\n%s", name, goodWant, body)
	}
}

func TestDoneFlash1735_PagesDropForgeries(t *testing.T) {
	f, _, phone := grantFixture(t)
	f.svc.SetStandingPages(&fakeStanding{views: []StandingView{}})
	f.svc.SetSchedulePages(&fakeSchedules{live: true})
	doneFlashCheck1735(t, phone, "list", "/ui/approve/", "3 approved", "Done: 3 approved.")
	doneFlashCheck1735(t, phone, "standing", "/ui/approve/standing", "pause", "Done: pause.")
	doneFlashCheck1735(t, phone, "schedules", "/ui/approve/schedules", "stopped", "Done: stopped.")

	_, _, memPhone := memoryFixture(t)
	doneFlashCheck1735(t, memPhone, "memory", "/ui/approve/memory/hermes-memory", "forgot 1", "Done: forgot 1.")

	pf, _, _ := newPushFixture(t)
	psrv := serve(t, pf)
	pphone := newBrowser(t, psrv)
	code, _, _ := pf.svc.StartPairing(context.Background(), "Pixel")
	pphone.pairWith(code)
	doneFlashCheck1735(t, pphone, "push", "/ui/approve/push", "on", "Done: notifications turned on.")
}

func TestDoneFlash1735_RefusedKeepsOnlyIDShape(t *testing.T) {
	f := newFixture(t)
	srv := serve(t, f)
	phone := newBrowser(t, srv)
	code, _, _ := f.svc.StartPairing(context.Background(), "Pixel")
	phone.pairWith(code)
	res, body := phone.do(http.MethodGet, "/ui/approve/?refused=apr_1,evil<script>,bad/id,apr_2", nil, nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("refused page: %d", res.StatusCode)
	}
	if strings.Contains(body, "evil") || strings.Contains(body, "bad/id") {
		t.Errorf("refused leaked non-id value:\n%s", body)
	}
	if !strings.Contains(body, "apr_1") || !strings.Contains(body, "apr_2") {
		t.Errorf("refused dropped valid ids:\n%s", body)
	}
}
