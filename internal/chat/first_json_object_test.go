package chat

import "testing"

// Issue #1615: FirstJSONObject is the single home for balanced-object
// extraction, formerly duplicated in fixitdoctor and projectwizard.
func TestFirstJSONObject(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{`pre {"a":1} post`, `{"a":1}`, true},
		{`{"a":{"b":2}}`, `{"a":{"b":2}}`, true},
		{`{"s":"}{"}`, `{"s":"}{"}`, true}, // braces inside a string
		{`{"s":"a\"}b"} rest`, `{"s":"a\"}b"}`, true},
		{`no object`, "", false},
		{`{"unterminated":`, "", false},
	}
	for _, c := range cases {
		got, ok := FirstJSONObject(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("FirstJSONObject(%q) = (%q,%v), want (%q,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}
