package approverdevice

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1808 (part of #1788): the four fields the #1736 amendment left
// unfiltered must go through shown, like the sentence. Rendering is the
// level at which the approver sees the text.
func TestApprovalPagesEscapeReasons_1808(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	payload := "a\u202eb\u200bc"
	for name, data := range map[string]any{
		"list.html": listData{Device: &Device{ID: "dev_0123456789abcdef", Label: "Pixel"}, Failed: []ApplyFailedRow{{ID: "apr_0123456789abcdef", Sentence: "plain", Reason: payload}}},
		"request.html": requestData{
			Req:       &persistence.AgentApprovalRequestRow{ID: "apr_0123456789abcdef", Kind: persistence.ApprovalKindWideningChange, Sentence: "plain", Status: persistence.ApprovalWithdrawn, WithdrawReason: payload, CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
			Desc:      &Description{Summary: "plain", Level: "low", Reasons: []string{payload}},
			Withdrawn: true, Pretty: "{}",
		},
	} {
		var buf bytes.Buffer
		if err := pages.ExecuteTemplate(&buf, name, data); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out := buf.String()
		for _, want := range []string{`\u202e`, `\u200b`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s lacks %s:\n%s", name, want, out)
			}
		}
		for _, raw := range []string{"\u202e", "\u200b"} {
			if strings.Contains(out, raw) {
				t.Errorf("%s shows raw invisible rune %q:\n%s", name, raw, out)
			}
		}
	}
}

// The preview block shows model-written, assistant-chosen and tool-call text.
// It is part of request.html, so its fields go through shown too (#1808).
func TestRequestPreviewEscapesUntrustedText_1808(t *testing.T) {
	payload := "a\u202eb\u200bc"
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	req := &persistence.AgentApprovalRequestRow{ID: "apr_0123456789abcdef", Sentence: "plain", Status: persistence.ApprovalPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	started := now
	completed := requestData{
		Req: req, Pretty: "{}", Pending: true,
		Preview: &PreviewView{
			State: persistence.WorkflowPreviewCompleted, Why: payload, StartedAt: &started, CostUSD: "0.10",
			Inputs:    payload,
			Reads:     []PreviewRead{{Tool: payload, Host: payload, Args: payload, Outcome: payload}},
			Steps:     []PreviewStep{{Name: payload, Role: payload, Outcome: payload}},
			Answer:    payload,
			Proposals: []PreviewProposal{{Action: payload, Status: payload, Args: payload}},
		},
	}
	noAnswer := requestData{
		Req: req, Pretty: "{}", Pending: true,
		Preview: &PreviewView{State: persistence.WorkflowPreviewFailed, Why: payload, StartedAt: &started, NoAnswer: payload},
	}
	unavailable := requestData{
		Req: req, Pretty: "{}", Pending: true,
		Preview: &PreviewView{Unavailable: payload},
	}
	for name, data := range map[string]requestData{"completed": completed, "noAnswer": noAnswer, "unavailable": unavailable} {
		var buf bytes.Buffer
		if err := pages.ExecuteTemplate(&buf, "request.html", data); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out := buf.String()
		for _, want := range []string{`\u202e`, `\u200b`} {
			if !strings.Contains(out, want) {
				t.Errorf("%s lacks %s:\n%s", name, want, out)
			}
		}
		for _, raw := range []string{"\u202e", "\u200b"} {
			if strings.Contains(out, raw) {
				t.Errorf("%s shows raw invisible rune %q:\n%s", name, raw, out)
			}
		}
	}
}

// The already-answered branch reads Req.ApplyError from the row itself; go
// through requestDataCtx, as the handler does, so the test pins the wiring
// too.
func TestRequestDataEscapesApplyError_1808(t *testing.T) {
	f := newFixture(t)
	// The ApplyError line is in the already-answered branch of request.html.
	f.svc.RegisterChoices(persistence.ApprovalKindWideningChange, func(persistence.AgentApprovalRequestRow) []Choice {
		return []Choice{{Value: "yes", Label: "Yes"}}
	})
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	req := &persistence.AgentApprovalRequestRow{
		ID: "apr_0123456789abcdef", Kind: persistence.ApprovalKindWideningChange,
		Sentence: "plain", Rendered: []byte(`{}`),
		Status: persistence.ApprovalApproved, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		ApplyError: "a\u202eb\u200bc",
	}
	d := f.svc.requestDataCtx(context.Background(), req, "")
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, "request.html", d); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{`\u202e`, `\u200b`} {
		if !strings.Contains(out, want) {
			t.Errorf("request.html lacks %s:\n%s", want, out)
		}
	}
	for _, raw := range []string{"\u202e", "\u200b"} {
		if strings.Contains(out, raw) {
			t.Errorf("request.html shows raw invisible rune %q:\n%s", raw, out)
		}
	}
	// The row's error is display-only input; it is not rewritten to escape.
	if req.ApplyError != "a\u202eb\u200bc" {
		t.Errorf("ApplyError changed: %q", req.ApplyError)
	}
}
