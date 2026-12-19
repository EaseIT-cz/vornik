package urlhost

import "testing"

// GitHub #1150 B1-F3: a URL may carry a secret in its userinfo, path or
// query, so logs and reports name its host only, and an unparsable URL
// names nothing rather than echoing itself.
func TestOf_HostOnlyNeverTheRawURL_1150(t *testing.T) {
	for raw, want := range map[string]string{
		"https://hooks.example/p?token=SECRET":        "hooks.example",
		"http://10.0.0.9:8080/hook":                   "10.0.0.9:8080",
		"https://user:pass@hooks.example/x":           "hooks.example",
		"not a url with a secret ://%zz?token=SECRET": "",
		"":                   "",
		"/relative/path?k=v": "",
	} {
		if got := Of(raw); got != want {
			t.Errorf("Of(%q) = %q, want %q", raw, got, want)
		}
	}
}
