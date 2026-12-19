package config

import (
	"reflect"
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
	// Claude's two callbacks and, since LLD 25 F7, ChatGPT's stable one.
	if len(got.AllowedRedirectURIs) != 3 || got.AllowedRedirectURIs[2] != "https://chatgpt.com/connector_platform_oauth_redirect" ||
		got.AccessTokenTTL.String() != "1h0m0s" || got.RefreshTokenTTL.Hours() != 30*24 {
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

// LLD 25 F7: an allowed_redirect_uris entry is https or a private-use
// scheme, never loopback (that comes from allow_loopback_redirects), never
// with a fragment.
func TestCompanionOAuthAllowedRedirects_F7(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://chatgpt.com/connector_platform_oauth_redirect": true,
		"cursor://anysphere.cursor-mcp/oauth/callback":          true,
		"http://example.com/cb":                                 false,
		"http://127.0.0.1:8080/cb":                              false,
		"https://127.0.0.1:8080/cb":                             false,
		"https://localhost/cb":                                  false,
		"https://claude.ai/cb#frag":                             false,
		"cursor:no-slashes":                                     false,
		"https:///cb":                                           false, // no host (review 2ea2 F1)
	} {
		c := CompanionOAuthConfig{Enabled: true, PublicURL: "https://vornik.example", AllowedRedirectURIs: []string{raw}}
		if err := c.validate(); (err == nil) != ok {
			t.Errorf("%q: validate = %v, want ok=%v", raw, err, ok)
		}
	}
}

// LLD 25 F11 (GitHub #1033 item 5): redirect presets add a named app's
// return addresses to whichever list applies, without replacing the
// defaults; unknown names refuse to load.
func TestCompanionOAuthRedirectPresets_F11(t *testing.T) {
	const cursor = "cursor://anysphere.cursor-mcp/oauth/callback"
	got := CompanionOAuthConfig{Enabled: true, PublicURL: "https://v.example", RedirectPresets: []string{"cursor"}}.Resolved().AllowedRedirectURIs
	want := append(append([]string(nil), DefaultCompanionOAuthRedirectURIs...), cursor)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("defaults + cursor: %v, want %v", got, want)
	}
	got = CompanionOAuthConfig{AllowedRedirectURIs: []string{"https://app.example/cb"}, RedirectPresets: []string{"cursor", "cursor"}}.Resolved().AllowedRedirectURIs
	if strings.Join(got, " ") != "https://app.example/cb "+cursor {
		t.Fatalf("operator list + cursor, once: %v", got)
	}
	got = CompanionOAuthConfig{AllowedRedirectURIs: []string{cursor}, RedirectPresets: []string{"cursor"}}.Resolved().AllowedRedirectURIs
	if len(got) != 1 {
		t.Fatalf("an address already listed is not repeated: %v", got)
	}
	err := CompanionOAuthConfig{Enabled: true, PublicURL: "https://v.example", RedirectPresets: []string{"windsurf"}}.validate()
	if err == nil || !strings.Contains(err.Error(), "windsurf") || !strings.Contains(err.Error(), "cursor") {
		t.Fatalf("an unknown preset: %v, want a refusal naming it and the known ones", err)
	}
	// Refused with the surface off too (review cf7f F2, code review ea09 F1).
	if err := (CompanionOAuthConfig{RedirectPresets: []string{"windsurf"}}).validate(); err == nil || !strings.Contains(err.Error(), "windsurf") {
		t.Fatalf("an unknown preset with the surface off: %v, want a refusal", err)
	}
	// The setting's help names every preset, so it cannot drift (ea09 F3).
	f, _ := reflect.TypeOf(CompanionOAuthConfig{}).FieldByName("RedirectPresets")
	for name := range companionOAuthRedirectPresets {
		if !strings.Contains(f.Tag.Get("doc"), name) {
			t.Fatalf("the redirect_presets doc does not name preset %q", name)
		}
	}
	for name, uris := range companionOAuthRedirectPresets {
		for _, u := range uris {
			if err := checkAllowedRedirect(u); err != nil {
				t.Fatalf("preset %s address %s fails checkAllowedRedirect: %v", name, u, err)
			}
		}
	}
}

// GitHub #1111 (LLD 25 amendment 2026-12-16): the home-assistant preset adds
// Home Assistant's account-linking callback on top of the defaults or the
// operator's list, so the operator no longer retypes Claude's and ChatGPT's
// callbacks to allow it.
func TestCompanionOAuthRedirectPresets_HomeAssistant_1111(t *testing.T) {
	const ha = "https://my.home-assistant.io/redirect/oauth"
	got := CompanionOAuthConfig{Enabled: true, PublicURL: "https://v.example", RedirectPresets: []string{"home-assistant"}}.Resolved().AllowedRedirectURIs
	want := append(append([]string(nil), DefaultCompanionOAuthRedirectURIs...), ha)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("defaults + home-assistant: %v, want %v", got, want)
	}
	got = CompanionOAuthConfig{AllowedRedirectURIs: []string{"https://app.example/cb"}, RedirectPresets: []string{"home-assistant", "cursor"}}.Resolved().AllowedRedirectURIs
	if strings.Join(got, " ") != "https://app.example/cb "+ha+" cursor://anysphere.cursor-mcp/oauth/callback" {
		t.Fatalf("operator list + home-assistant + cursor: %v", got)
	}
	c := CompanionOAuthConfig{Enabled: true, PublicURL: "https://v.example", RedirectPresets: []string{"home-assistant"}}
	if err := c.validate(); err != nil {
		t.Fatalf("home-assistant must be a known preset: %v", err)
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
