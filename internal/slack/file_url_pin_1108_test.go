package slack

import "testing"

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
