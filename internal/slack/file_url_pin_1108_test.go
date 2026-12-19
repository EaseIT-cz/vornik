package slack

import (
	"strings"
	"testing"
)

// GitHub #1108 (added, 2026.12.3 audit g4-6): the file-URL pin admitted the
// configured API host under any scheme, so with the production base
// https://slack.com/api a file URL http://slack.com/... passed and the bot
// token would have gone out in plaintext. The configured host now passes
// only under the base's own scheme; a test stub on http keeps working.
func TestCheckSlackFileURL_ConfiguredHostNeedsItsScheme_1108(t *testing.T) {
	prod := &Channel{apiBaseURL: defaultAPIBaseURL}
	for _, raw := range []string{"http://slack.com/files/x", "ftp://slack.com/x", "http://files.slack.com/x"} {
		if err := prod.checkSlackFileURL(raw); err == nil {
			t.Errorf("%s passed the pin", raw)
		}
	}
	for _, raw := range []string{"https://slack.com/files/x", "https://files.slack.com/x"} {
		if err := prod.checkSlackFileURL(raw); err != nil {
			t.Errorf("%s refused: %v", raw, err)
		}
	}
	stub := &Channel{apiBaseURL: "http://127.0.0.1:4242/api"}
	if err := stub.checkSlackFileURL("http://127.0.0.1:4242/files/x"); err != nil {
		t.Errorf("the test stub's own host refused: %v", err)
	}
	if err := stub.checkSlackFileURL("https://127.0.0.1:4242/files/x"); err == nil {
		t.Error("the stub host under another scheme passed")
	}
}

// GitHub #1150 E1-F7 (the 2026.12.4 audit): the refusal said "not an https
// Slack URL" even where an http configured base is the allowed one. It now
// names what is allowed: https Slack, or the configured API host's scheme
// and host.
func TestCheckSlackFileURL_RefusalNamesWhatIsAllowed_1150(t *testing.T) {
	stub := &Channel{apiBaseURL: "http://127.0.0.1:4242/api"}
	err := stub.checkSlackFileURL("https://evil.example/files/x")
	if err == nil {
		t.Fatal("a foreign host passed")
	}
	for _, want := range []string{"https://slack.com", "http://127.0.0.1:4242"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %s", err, want)
		}
	}
	if strings.Contains(err.Error(), "not an https Slack URL") {
		t.Errorf("refusal %q states the old, wrong rule", err)
	}
}
