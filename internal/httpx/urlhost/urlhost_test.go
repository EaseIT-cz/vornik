package urlhost

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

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

type brokenLine struct{}

func (brokenLine) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

// GitHub #1404: the error of a failed call named the whole address, token and all.
func TestRedactError_KeepsTheHostAndTheCause_1404(t *testing.T) {
	for _, address := range []string{
		"https://api.example/botSECRET/getMe",
		"https://user:SECRET@api.example/x",
		"https://api.example/x?key=SECRET",
	} {
		resp, err := (&http.Client{Transport: brokenLine{}}).Get(address)
		if resp != nil {
			_ = resp.Body.Close()
		}
		got := RedactError(err)
		if !errors.Is(got, context.DeadlineExceeded) || !strings.Contains(got.Error(), `"https://api.example/<redacted>"`) || strings.Contains(got.Error(), "SECRET") {
			t.Errorf("%s: %v", address, got)
		}
		var ue *url.Error
		if !errors.As(got, &ue) || !ue.Timeout() || strings.Contains(ue.URL, "SECRET") {
			t.Errorf("%s: the chain lost the timeout or holds the address: %#v", address, ue)
		}
	}
	token := "SECRET\n" // pasted with its line break
	_, err := http.NewRequest(http.MethodGet, "https://api.example/bot"+token+"/getMe", nil)
	if got := RedactError(err); got == nil || strings.Contains(got.Error(), "SECRET") {
		t.Errorf("an address that does not parse: %v", got)
	}
	plain := errors.New("plain")
	if RedactError(nil) != nil || RedactError(plain) != plain {
		t.Error("an error without an address was changed")
	}
}
