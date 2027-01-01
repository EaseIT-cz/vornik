package textutil

import "testing"

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"":              `''`,
		"it's":          `'it'"'"'s'`,
		"$(id) `id` &;": "'$(id) `id` &;'",
	} {
		if got := ShellQuote(in); got != want {
			t.Errorf("%q: got %s, want %s", in, got, want)
		}
	}
}
