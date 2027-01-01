package approverdevice

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1736 (audit #1697): approval pages must not show bidi overrides
// or zero-width characters as-is; the stored bytes and hash stay untouched.
func TestRequestDataEscapesBidiAndZeroWidth(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC)
	req := &persistence.AgentApprovalRequestRow{
		ID: "apr_0123456789abcdef", Kind: persistence.ApprovalKindBrokerAction,
		Sentence:       "broker write",
		Rendered:       []byte(`{"note":"a` + "\u202e" + `b` + "\u200b" + `c café naïve ✓🚀"}`),
		RenderedSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Status:         persistence.ApprovalPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	d := f.svc.requestDataCtx(context.Background(), req, "")
	for _, want := range []string{`\u202e`, `\u200b`, `café`, `naïve`, `✓🚀`} {
		if !strings.Contains(d.Pretty, want) {
			t.Errorf("Pretty lacks %q:\n%s", want, d.Pretty)
		}
	}
	for _, raw := range []string{"\u202e", "\u200b"} {
		if strings.Contains(d.Pretty, raw) {
			t.Errorf("Pretty shows raw invisible rune %q:\n%s", raw, d.Pretty)
		}
	}
	// The row passed in is display-only input; its hash is not recomputed here.
	if req.RenderedSHA256 != "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" {
		t.Errorf("RenderedSHA256 changed: %s", req.RenderedSHA256)
	}
}

// The assistant's words reach the request page escaped (review of draft
// #1778); since #1737 the list, which shows the sentence, has none of them.
func TestApprovalSentenceIsShownEscaped_1736(t *testing.T) {
	f := newFixture(t)
	phone := newBrowser(t, serve(t, f))
	code, _, _ := f.svc.StartPairing(context.Background(), "Pixel")
	phone.pairWith(code)
	req := hermesRequest("aa1737")
	req.Description = "recursive\u202e delete\u200b café"
	if _, err := f.svc.FileHostAction(context.Background(), "hermes", req); err != nil {
		t.Fatal(err)
	}
	_, list := phone.do(http.MethodGet, "/ui/approve/", nil, nil)
	if !strings.Contains(list, "safety rules flagged.") || strings.Contains(list, "recursive") {
		t.Error("the list shows the assistant's words")
	}
	_, page := phone.do(http.MethodGet, "/ui/approve/"+HostActionID("hermes", "aa1737"), nil, nil)
	if !strings.Contains(page, `<p>recursive\u202e delete\u200b café</p>`) || strings.ContainsAny(page, "\u202e\u200b") {
		t.Error("the request page shows the assistant's words as they are")
	}
}
