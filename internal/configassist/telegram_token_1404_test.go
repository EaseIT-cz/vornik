package configassist

import "testing"

// GitHub #1404: the second part of a Telegram token has 35 characters, below
// the screen's 40-character catch-all.
func TestConsultScreen_TelegramToken_1404(t *testing.T) {
	const tok = "123456789:AAFakeTokenForTestsOnly_0123456-abc" // made up
	for _, q := range []string{"why does " + tok + " fail?", "https://api.telegram.org/bot" + tok + "/getMe fails",
		"?next=%2Fbot123456789%3AAAFakeTokenForTestsOnly_0123456-abc%2FgetMe"} {
		if !questionCarriesSecret(q) {
			t.Errorf("a Telegram token was not screened in %q", q)
		}
	}
	if questionCarriesSecret("why did the run at 21:46:15 stop?") {
		t.Error("a time of day was taken for a secret")
	}
}
