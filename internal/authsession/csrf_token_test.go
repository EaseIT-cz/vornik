package authsession

import (
	"strings"
	"testing"
)

// GitHub #1707: the token belongs to one session and does not reveal it.
func TestCSRFToken1707(t *testing.T) {
	a := CSRFToken("session-a")
	if a != CSRFToken("session-a") || a == CSRFToken("session-b") || len(a) != 43 || strings.Contains(a, "session-a") {
		t.Fatalf("token %q", a)
	}
}
