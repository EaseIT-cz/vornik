package github

import "testing"

// GitHub #1023 item 5 (the 2026.12.2 audit, review 45ae F4): HandMadeApps
// returns a copy, so a caller that changes it cannot change the channel's
// App set behind its lock-free swap.
func TestHandMadeAppsReturnsACopy1023(t *testing.T) {
	c := &Channel{}
	c.SetHandMadeApps(map[int64]string{7: "secret"})
	got := c.HandMadeApps()
	got[7] = "changed"
	got[8] = "added"
	if again := c.HandMadeApps(); len(again) != 1 || again[7] != "secret" {
		t.Fatalf("the channel's set changed through a returned map: %v", again)
	}
}
