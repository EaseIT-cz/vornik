package approverdevice

import (
	"context"
	"strings"
	"testing"
)

// GitHub #1736: Hermes command and pattern shown escaped, stored row unchanged.
func TestHostPageDataEscapesBidiAndZeroWidth(t *testing.T) {
	f, _ := hostFixture(t)
	ctx := context.Background()
	req := hermesRequest("aa1736")
	req.Command = "echo a\u202eb\u200bc café ✓🚀"
	req.PatternKey = "pat\u202e\u200btern"
	if _, err := f.svc.FileHostAction(ctx, "hermes", req); err != nil {
		t.Fatal(err)
	}
	id := HostActionID("hermes", "aa1736")
	stored, err := f.repo.GetRequest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	p := f.svc.hostPageData(*stored)
	if p == nil {
		t.Fatal("hostPageData returned nil")
	}
	for _, want := range []string{`\u202e`, `\u200b`, `café`, `✓🚀`} {
		if !strings.Contains(p.Command, want) {
			t.Errorf("Command lacks %q: %q", want, p.Command)
		}
	}
	if strings.Contains(p.Command, "\u202e") || strings.Contains(p.Command, "\u200b") {
		t.Errorf("Command shows raw invisible runes: %q", p.Command)
	}
	if !strings.Contains(p.PatternKey, `\u202e`) || !strings.Contains(p.PatternKey, `\u200b`) {
		t.Errorf("PatternKey not escaped: %q", p.PatternKey)
	}
	// Storage unchanged: Rendered still holds the raw command bytes.
	if !strings.Contains(string(stored.Rendered), "\u202e") {
		t.Errorf("stored Rendered lost raw command: %s", stored.Rendered)
	}
	// The page also goes through requestData; its Pretty must be escaped too.
	d := f.svc.requestData(stored, "")
	if strings.Contains(d.Pretty, "\u202e") || !strings.Contains(d.Pretty, `\u202e`) {
		t.Errorf("request Pretty not escaped: %s", d.Pretty)
	}
}
