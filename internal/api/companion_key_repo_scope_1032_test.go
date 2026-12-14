package api

import (
	"strings"
	"testing"
)

// GitHub #1032: one repo-scope rule for the grant API, consent and the
// editors: trimmed, empty allowed, at most rememberMaxRepoScopeBytes.
func TestCheckRepoScope_1032(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"  github.com/a/b ", "github.com/a/b"}, // trimmed
		{"", ""},
		{"*", "*"},
		{strings.Repeat("x", 512), strings.Repeat("x", 512)},
	} {
		got, err := CheckRepoScope(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("CheckRepoScope(%q) = %q, %v", tc.in, got, err)
		}
	}
	if _, err := CheckRepoScope(strings.Repeat("x", 513)); err == nil {
		t.Error("a 513-byte scope was accepted")
	}
}
