package github

import "testing"

// GitHub #1260: the push carries the App's token, so a clone's host is compared
// with this one.
func TestRepoHost(t *testing.T) {
	for api, want := range map[string]string{
		"https://api.github.com":          "github.com",
		"https://api.acme.ghe.com":        "acme.ghe.com",
		"https://git.example.org/api/v3":  "git.example.org",
		"https://api.example.org/api/v3/": "api.example.org",
	} {
		if got := (&Provider{apiBaseURL: api}).RepoHost(); got != want {
			t.Errorf("%s: got %q, want %q", api, got, want)
		}
	}
}
