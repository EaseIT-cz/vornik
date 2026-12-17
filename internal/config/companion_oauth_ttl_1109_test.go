package config

import (
	"strings"
	"testing"
)

// GitHub #1109 (LLD 22, amendment 2026-12-16): a member entry's default
// remember expiry is refused at load outside 0 to 3650 days.
func TestCompanionOAuth1109_RememberDefaultTTLBounds(t *testing.T) {
	base := func() CompanionOAuthConfig {
		return CompanionOAuthConfig{
			Enabled:       true,
			PublicURL:     "https://vornik.example",
			MemberDefault: &CompanionOAuthMemberDefault{Project: "home", MemoryWrite: true},
		}
	}
	for _, bad := range []int{-1, 3651} {
		c := base()
		c.MemberDefault.RememberDefaultTTLDays = bad
		if err := c.validate(); err == nil || !strings.Contains(err.Error(), "member_default.remember_default_ttl_days") {
			t.Fatalf("member_default %d: err = %v", bad, err)
		}
		c = base()
		c.MemberProjects = []CompanionOAuthMemberDefault{{Project: "household", MemoryWrite: true, RememberDefaultTTLDays: bad}}
		if err := c.validate(); err == nil || !strings.Contains(err.Error(), "member_projects[0].remember_default_ttl_days") {
			t.Fatalf("member_projects %d: err = %v", bad, err)
		}
	}
	c := base()
	c.MemberDefault.RememberDefaultTTLDays = 3650
	c.MemberProjects = []CompanionOAuthMemberDefault{{Project: "household", MemoryWrite: true, RememberDefaultTTLDays: 3650}}
	if err := c.validate(); err != nil {
		t.Fatalf("3650 is allowed: %v", err)
	}
}
