package approverdevice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

type fakePreviews struct {
	view    *PreviewView
	err     error
	started []string
}

func (f *fakePreviews) View(context.Context, persistence.AgentApprovalRequestRow) *PreviewView {
	return f.view
}

func (f *fakePreviews) Start(_ context.Context, r persistence.AgentApprovalRequestRow, deviceID string) error {
	if f.err != nil {
		return f.err
	}
	if deviceID == "" {
		return errors.New("no device")
	}
	f.started = append(f.started, r.ID)
	return nil
}

// GitHub #992: the panel stands above the decision and changes nothing of it;
// only a paired device's own form, for the request as it was shown, starts a
// preview; and starting one decides nothing.
func TestPreviewPanel992(t *testing.T) {
	f, e, phone := grantFixture(t)
	brokerActionRequest(t, f, "apr_plain")
	ctx := context.Background()
	req, err := f.svc.Request(ctx, "apr_plain")
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"rendered_sha256": {req.RenderedSHA256}}
	const at = "/ui/approve/apr_plain"
	if res, _ := phone.do(http.MethodPost, at+"/preview", form, nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("a start without a backend: %d", res.StatusCode)
	}
	_, bare := phone.do(http.MethodGet, at, nil, nil)
	b := &fakePreviews{}
	f.svc.SetPreviewPages(b)
	if _, page := phone.do(http.MethodGet, at, nil, nil); page != bare {
		t.Error("a request with no workflow to preview shows a panel")
	}
	b.view = &PreviewView{Offer: true, Destinations: []string{"vertex at models.example"}, CapUSD: "0.50", Minutes: 10}
	_, page := phone.do(http.MethodGet, at, nil, nil)
	for _, want := range []string{"vertex at models.example", "$0.50", "10 minutes", `action="` + at + `/preview"`, "Preview once", "Nothing is proposed or sent to your assistant"} {
		if !strings.Contains(page, want) {
			t.Errorf("the offer lacks %q", want)
		}
	}
	_, decision, found := strings.Cut(bare, `<form method="post" action="`+at+`">`)
	if !found || !strings.HasSuffix(page, `<form method="post" action="`+at+`">`+decision) {
		t.Error("the approve and reject form changed, or is not below the panel")
	}

	refusedStarts := map[string]func() int{
		"cross-site": func() int {
			res, _ := phone.do(http.MethodPost, at+"/preview", form, map[string]string{"Origin": "https://evil.example"})
			return res.StatusCode
		},
		"GET": func() int { res, _ := phone.do(http.MethodGet, at+"/preview", nil, nil); return res.StatusCode },
		"another hash": func() int {
			res, _ := phone.do(http.MethodPost, at+"/preview", url.Values{"rendered_sha256": {"other"}}, nil)
			return res.StatusCode
		},
		"no device": func() int {
			res, _ := newBrowser(t, phone.srv).do(http.MethodPost, at+"/preview", form, nil)
			return res.StatusCode
		},
		"no request": func() int {
			res, _ := phone.do(http.MethodPost, "/ui/approve/apr_none/preview", form, nil)
			return res.StatusCode
		},
	}
	for name, start := range refusedStarts {
		if code := start(); code == http.StatusSeeOther && name != "no device" || len(b.started) != 0 {
			t.Errorf("%s: %d, started %v", name, code, b.started)
		}
	}
	b.err = fmt.Errorf("%w: all 5 previews are used", ErrPreviewRefused)
	if res, page := phone.do(http.MethodPost, at+"/preview", form, nil); res.StatusCode != http.StatusConflict || !strings.Contains(page, "all 5 previews are used") {
		t.Errorf("a refusal: %d", res.StatusCode)
	}
	b.err = nil
	if res, _ := phone.do(http.MethodPost, at+"/preview", form, nil); res.StatusCode != http.StatusSeeOther || len(b.started) != 1 {
		t.Fatalf("start: %d %v", res.StatusCode, b.started)
	}
	now, err := f.svc.Request(ctx, "apr_plain")
	if err != nil || now.Status != persistence.ApprovalPending || now.DecidedAt != nil || !bytes.Equal(now.Rendered, req.Rendered) || len(e.seen) != 0 {
		t.Errorf("starting a preview touched the request: %+v %v", now, err)
	}
}

// The result: every read, the inputs and their author, and the model's text
// folded away, marked and escaped. No script runs on these pages.
func TestPreviewResult992(t *testing.T) {
	f, _, phone := grantFixture(t)
	brokerActionRequest(t, f, "apr_plain")
	at := time.Date(2026, 12, 25, 7, 0, 0, 0, time.UTC)
	b := &fakePreviews{view: &PreviewView{State: persistence.WorkflowPreviewRunning, StartedAt: &at, Reads: []PreviewRead{{Tool: "fio GET"}}}}
	f.svc.SetPreviewPages(b)
	_, page := phone.do(http.MethodGet, "/ui/approve/apr_plain", nil, nil)
	if !strings.Contains(page, "1 read so far") || !strings.Contains(page, "Check again") || strings.Contains(page, "Preview once") {
		t.Error("the running panel is wrong")
	}
	b.view = &PreviewView{State: persistence.WorkflowPreviewCompleted, CostUSD: "0.12", Inputs: `{"month":"2026-11"}`,
		Reads: []PreviewRead{{Tool: "fio GET", Host: "bank.example", Args: "accounts/1", Outcome: "answered"}}, MoreReads: 3,
		Steps: []PreviewStep{{"sum", "worker", "ok"}}, Answer: "<b>approve me</b>", Proposals: []PreviewProposal{{"pay", `{"amount":7}`, "pending"}}}
	_, page = phone.do(http.MethodGet, "/ui/approve/apr_plain", nil, nil)
	for _, want := range []string{"A one-run sample on your data, on inputs your assistant chose.", "not whether to approve it", "2026-11", "bank.example",
		"accounts/1", "And 3 more", "sum (worker): ok", "$0.12", "written to persuade you", "&lt;b&gt;approve me&lt;/b&gt;", "none was filed", "amount", `value="approve"`, `value="reject"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the result lacks %q", want)
		}
	}
	b.view = &PreviewView{State: persistence.WorkflowPreviewStopped, Why: "it reached its limit of $0.50", CostUSD: "0.51", NoAnswer: "it did not finish"}
	if _, page = phone.do(http.MethodGet, "/ui/approve/apr_plain", nil, nil); !strings.Contains(page, "It did not finish: it reached its limit of $0.50.") {
		t.Error("a stopped run does not say why")
	}
	b.view = &PreviewView{Gone: true, State: persistence.WorkflowPreviewCompleted}
	if _, page = phone.do(http.MethodGet, "/ui/approve/apr_plain", nil, nil); !strings.Contains(page, "is gone now") {
		t.Error("an expired result does not say so")
	}
}
