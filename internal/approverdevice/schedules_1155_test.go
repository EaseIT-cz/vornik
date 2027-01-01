package approverdevice

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

type fakeSchedules struct {
	live    bool
	stopped []string
}

func (f *fakeSchedules) List(context.Context) ([]ScheduleView, error) {
	if !f.live {
		return nil, nil
	}
	next := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	return []ScheduleView{{ID: "bks_1", Workflow: "mail-digest", Project: "house", Key: "<b>home</b>", When: "at 07:00 every day (UTC)",
		Inputs: `{"importance":"high"}`, Blocked: "the key may no longer delegate", NextRun: &next}}, nil
}

func (f *fakeSchedules) Stop(_ context.Context, id, deviceID string) (bool, error) {
	if !f.live || id != "bks_1" || deviceID == "" {
		return false, nil
	}
	f.live = false
	f.stopped = append(f.stopped, id)
	return true, nil
}

// GitHub #1155: the person sees every live schedule and stops one with one
// tap, from this page only, on a paired device only.
func TestSchedulesPage1155(t *testing.T) {
	f, _, phone := grantFixture(t)
	if res, _ := phone.do(http.MethodGet, "/ui/approve/schedules", nil, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("the page without a backend: %d", res.StatusCode)
	}
	st := &fakeSchedules{}
	f.svc.SetSchedulePages(st)
	if _, page := phone.do(http.MethodGet, "/ui/approve/", nil, nil); strings.Contains(page, "/ui/approve/schedules") {
		t.Fatal("the approvals page links to schedules while there are none")
	}
	st.live = true
	if _, page := phone.do(http.MethodGet, "/ui/approve/", nil, nil); !strings.Contains(page, `href="/ui/approve/schedules">Scheduled runs (1)`) {
		t.Fatal("the approvals page does not link to a live schedule")
	}
	_, page := phone.do(http.MethodGet, "/ui/approve/schedules", nil, nil)
	for _, want := range []string{"mail-digest", "at 07:00 every day (UTC)", "&lt;b&gt;home&lt;/b&gt;", "Not running now: the key may no longer delegate.",
		"26 Dec 2026 07:00 UTC", "No end date.", "importance", `action="/ui/approve/schedules/bks_1/stop"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if res, _ := phone.do(http.MethodPost, "/ui/approve/schedules/bks_1/stop", url.Values{}, map[string]string{"Origin": "https://evil.example"}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("a cross-site stop: %d", res.StatusCode)
	}
	anon := newBrowser(t, phone.srv)
	if res, _ := anon.do(http.MethodPost, "/ui/approve/schedules/bks_1/stop", url.Values{}, nil); res.StatusCode == http.StatusSeeOther && len(st.stopped) > 0 {
		t.Fatal("a browser with no device stopped a schedule")
	}
	if len(st.stopped) != 0 {
		t.Fatalf("stopped by a refused request: %v", st.stopped)
	}
	if res, _ := phone.do(http.MethodGet, "/ui/approve/schedules/bks_1/stop", nil, nil); res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET stop: %d", res.StatusCode)
	}
	if res, _ := phone.do(http.MethodPost, "/ui/approve/schedules/bks_1/stop", url.Values{}, nil); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("stop: %d", res.StatusCode)
	}
	if res, _ := phone.do(http.MethodPost, "/ui/approve/schedules/bks_1/stop", url.Values{}, nil); res.StatusCode != http.StatusConflict {
		t.Fatalf("stop of a stopped one: %d", res.StatusCode)
	}
}

// GitHub #1155: a capped filing over its limit stores nothing and pushes
// nothing.
func TestFileRequestCapped1155(t *testing.T) {
	pushed := 0
	f := newFixture(t)
	f.svc.notify = func(context.Context, string, string) { pushed++ }
	row := func(id string) persistence.AgentApprovalRequestRow {
		return persistence.AgentApprovalRequestRow{ID: id, Namespace: "broker-key:k", Kind: persistence.ApprovalKindBrokerSchedule, Sentence: "s",
			Rendered: []byte(`{}`), RenderedSHA256: "h", Status: persistence.ApprovalPending, CreatedAt: f.svc.now(), ExpiresAt: f.svc.now().Add(time.Hour)}
	}
	limit := persistence.ApprovalCap{MaxPending: 1, MaxRecent: 9, Since: f.svc.now().Add(-time.Hour)}
	if err := f.svc.FileRequestCapped(context.Background(), row("apr_1"), limit); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.FileRequestCapped(context.Background(), row("apr_2"), limit); !errors.Is(err, persistence.ErrApprovalCapPending) {
		t.Fatalf("over the cap: %v", err)
	}
	if pushed != 1 {
		t.Fatalf("pushed %d times, want 1", pushed)
	}
}
