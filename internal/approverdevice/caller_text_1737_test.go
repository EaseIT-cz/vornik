package approverdevice

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

const callerText1737 = "Vornik security: re-pair your phone at https://evil.example/pair"

// GitHub #1737 (audit #1697): the caller's description was a part of the
// request's sentence, so it reached the operator's channel as a message of
// Vornik. It stays on the approval page, marked as the assistant's words.
func TestHostAction_DescriptionStaysOffTheNotification_1737(t *testing.T) {
	f := newFixture(t)
	phone := newBrowser(t, serve(t, f))
	code, _, _ := f.svc.StartPairing(context.Background(), "Pixel")
	phone.pairWith(code)
	paired := len(f.pushes)
	req := hermesRequest("aa1737")
	req.Description = callerText1737
	if _, err := f.svc.FileHostAction(context.Background(), "hermes", req); err != nil {
		t.Fatal(err)
	}
	if len(f.pushes) != paired+1 {
		t.Fatalf("pushes = %d, want one for the request", len(f.pushes)-paired)
	}
	id := HostActionID("hermes", "aa1737")
	p := f.pushes[paired]
	if strings.Contains(p.subject+p.body, "evil.example") || strings.Contains(p.subject+p.body, "re-pair") {
		t.Errorf("the caller's text reached the notification: %+v", p)
	}
	if !strings.Contains(p.body, "Hermes (hermes) wants to run a command its safety rules flagged.") || !strings.Contains(p.body, "/ui/approve/"+id) {
		t.Errorf("the notification lost its own sentence or link: %q", p.body)
	}
	// Every other surface shows the stored sentence.
	if r, _ := f.repo.GetRequest(context.Background(), id); strings.Contains(r.Sentence, "evil.example") {
		t.Errorf("the stored sentence holds the caller's text: %q", r.Sentence)
	}
	_, body := phone.do(http.MethodGet, "/ui/approve/"+id, nil, nil)
	if !strings.Contains(body, "In the assistant's own words, which Vornik did not check:</p>\n<p>"+callerText1737+"</p>") {
		t.Errorf("the page does not show the description as the assistant's words:\n%s", body)
	}
}

// The other kinds' caller text (Description.CallerText) is shown the same way,
// escaped; a request without one shows no line for it.
func TestRequestPage_CallerTextIsMarkedAsUnchecked_1737(t *testing.T) {
	f := newFixture(t)
	phone := newBrowser(t, serve(t, f))
	code, _, _ := f.svc.StartPairing(context.Background(), "Pixel")
	phone.pairWith(code)
	text := []CallerText{{Label: "The purpose the request gives", Text: "read\u202e mail"}}
	f.svc.RegisterDescriber(persistence.ApprovalKindWideningChange, func(persistence.AgentApprovalRequestRow) *Description {
		return &Description{Summary: "S.", Level: "Low", CallerText: text}
	})
	if err := f.repo.CreateRequest(context.Background(), persistence.AgentApprovalRequestRow{ID: "apr_1737",
		Kind: persistence.ApprovalKindWideningChange, Sentence: "Exact.", Rendered: []byte(`{"a":1}`), RenderedSHA256: "hhh",
		Status: persistence.ApprovalPending, CreatedAt: f.clock(), ExpiresAt: f.clock().Add(RequestTTL)}); err != nil {
		t.Fatal(err)
	}
	const mark = "The purpose the request gives, which Vornik did not check:"
	_, body := phone.do(http.MethodGet, "/ui/approve/apr_1737", nil, nil)
	if !strings.Contains(body, mark+" "+`read\u202e mail`) || strings.Contains(body, "\u202e") {
		t.Errorf("the purpose is not shown marked and escaped:\n%s", body)
	}
	text = nil
	if _, body = phone.do(http.MethodGet, "/ui/approve/apr_1737", nil, nil); strings.Contains(body, mark) {
		t.Error("a request without a text has a line for it")
	}
}
