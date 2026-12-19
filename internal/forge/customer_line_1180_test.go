package forge

import (
	"strings"
	"testing"
)

// GitHub #1180: the customer line's rules, shared by every provider.

func TestHasCustomerLine_1180(t *testing.T) {
	for body, want := range map[string]bool{
		"**For the customer:** you get X\n\nrest":                true,
		"intro\n\n  **For the customer:** further down":          true, // anywhere, so the run never adds a second
		"### For the customer\n\nYour assistant answers faster.": true, // the issue form's heading
		"Nothing about customers here.":                          false,
		"For the customer: without the bold prefix":              false,
	} {
		if got := HasCustomerLine(body); got != want {
			t.Errorf("HasCustomerLine(%q) = %v, want %v", body, got, want)
		}
	}
}

func TestValidateCustomerLine_1180(t *testing.T) {
	ok := []string{
		"Your assistant answers on your phone even when the laptop is asleep.",
		strings.Repeat("é", MaxCustomerLineRunes), // exactly 200 runes, 400 bytes: runes count, not bytes
	}
	for _, l := range ok {
		if err := ValidateCustomerLine(l); err != nil {
			t.Errorf("ValidateCustomerLine(%.30q…) = %v, want nil", l, err)
		}
	}
	bad := map[string]string{
		"empty":        "   ",
		"two lines":    "one\ntwo",
		"over 200":     strings.Repeat("é", MaxCustomerLineRunes+1),
		"a mention":    "ask @someone",
		"a backtick":   "set `x`",
		"https link":   "see https://example.org",
		"http link":    "see HTTP://example.org",
		"www":          "see www.example.org",
		"an issue ref": "fixes #12",
		"not UTF-8":    "bad \xff byte",
	}
	for name, l := range bad {
		if err := ValidateCustomerLine(l); err == nil {
			t.Errorf("%s: ValidateCustomerLine(%q) = nil, want a refusal", name, l)
		}
	}
}

func TestWithCustomerLine_1180(t *testing.T) {
	got := WithCustomerLine("Body.\n", CustomerLineText(" You get X. ", "This was written by an AI agent, not a human. More: https://v.example/ai"))
	want := "**For the customer:** You get X. _(This was written by an AI agent, not a human. More: https://v.example/ai)_\n\nBody.\n"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if got := WithCustomerLine("B", CustomerLineText("X", "")); got != "**For the customer:** X\n\nB" {
		t.Fatalf("without a notice: %q", got)
	}
}
