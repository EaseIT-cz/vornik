package config

import (
	"strings"
	"testing"
)

// GitHub #673 (LLD 25 F2.1): the companion OAuth surface is off by default
// and needs an HTTPS public origin when on.
func TestCompanionOAuthValidate673(t *testing.T) {
	var off CompanionOAuthConfig
	if err := off.validate(); err != nil {
		t.Fatalf("off by default must validate: %v", err)
	}
	on := CompanionOAuthConfig{Enabled: true}
	for base, want := range map[string]string{
		"":                       "public_url",
		"http://vornik.example":  "https",
		"https://vornik.example": "",
	} {
		c := on
		c.PublicURL = base
		err := c.validate()
		if want == "" && err != nil {
			t.Errorf("%q: %v", base, err)
		}
		if want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: got %v, want an error naming %s", base, err, want)
		}
	}
	got := on.Resolved()
	if len(got.AllowedRedirectURIs) != 2 || got.AccessTokenTTL.String() != "1h0m0s" || got.RefreshTokenTTL.Hours() != 30*24 {
		t.Fatalf("defaults %+v", got)
	}
	custom := CompanionOAuthConfig{Enabled: true, PublicURL: "https://vornik.example", AllowedRedirectURIs: []string{"http://insecure/cb"}}
	if err := custom.validate(); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("a non-HTTPS redirect URI must be refused: %v", err)
	}
	noProject := CompanionOAuthConfig{Enabled: true, PublicURL: "https://vornik.example", MemberDefault: &CompanionOAuthMemberDefault{}}
	if err := noProject.validate(); err == nil || !strings.Contains(err.Error(), "project") {
		t.Fatalf("a member_default with no project must be refused: %v", err)
	}
}

func TestCompanionAuthorAttributionDefaultsOn(t *testing.T) {
	var c CompanionConfig
	if !c.AuthorAttributionEnabled() {
		t.Fatal("unset must mean on")
	}
	off := false
	c.AuthorAttribution = &off
	if c.AuthorAttributionEnabled() {
		t.Fatal("false must mean off")
	}
	on := true
	c.AuthorAttribution = &on
	if !c.AuthorAttributionEnabled() {
		t.Fatal("true must mean on")
	}
}
