package persistence

import "testing"

// Issue #1615: EscapeDSNValue is the single home for libpq key=value
// quoting, formerly escapeDSNValue (postgres) and dsnValue (dbbootstrap).
func TestEscapeDSNValue(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"vornik", "vornik"},
		{"my host", `'my host'`},
		{`it's`, `'it\'s'`},
		{`a\b`, `'a\\b'`},
		{"", `''`},
		{"a\tb", "'a\tb'"},
	}
	for _, c := range cases {
		if got := EscapeDSNValue(c.in); got != c.want {
			t.Errorf("EscapeDSNValue(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
