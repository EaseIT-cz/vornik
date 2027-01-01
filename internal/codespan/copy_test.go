package codespan

import "testing"

// GitHub #1383: the value a person copies is exactly the value.
func TestQuoteThenFindReturnsTheValue1383(t *testing.T) {
	for _, v := range []string{
		"hunter2-xY9", `a<b>&c_d*e~f\g"h`, "a`b", "`a", "a`", "``", "a``b`c", " padded ", " `x` ", "```", "ž🔑x",
		"line one\nline two", "a\n```\nb", "  indented\n\ttab\n", "`\n`",
	} {
		text := "Password: " + Quote(v) + "\nnext line with a stray ` tick"
		got := Find(text)
		if len(got) != 1 || got[0].Value != v {
			t.Errorf("value %q sent as %q came back as %+v", v, text, got)
		}
	}
}

func TestFind1383(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{"none", "it's plain", nil},
		{"two on a line", "user `bob` pass `s3`", []string{"bob", "s3"}},
		{"never closed", "a ` b", nil},
		{"not across lines", "a `b\nc` d", nil},
		{"fence with a language", "x\n```text\npw1\n```\ny `z`", []string{"pw1", "z"}},
		{"fence inside a list", "- key:\n  ```\n  pw1\n    pw2\n  ```\n", []string{"pw1\n  pw2"}},
		{"fence still open while streaming", "x\n```\npw1", nil},
		{"open fence does not hide a later span", "```\nabc `pw1` d", []string{"pw1"}},
		{"three ticks on one line", "```pw1```", []string{"pw1"}},
		{"nothing inside", "`` ` ` ```\n```", nil},
	} {
		got := Find(tc.text)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %+v, want %q", tc.name, got, tc.want)
			continue
		}
		for i, r := range got {
			if r.Value != tc.want[i] {
				t.Errorf("%s: value %q, want %q", tc.name, r.Value, tc.want[i])
			}
		}
	}
}
