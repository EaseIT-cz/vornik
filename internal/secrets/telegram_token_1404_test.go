package secrets

import (
	"encoding/json"
	"strings"
	"testing"
)

// GitHub #1404: a Telegram bot token matched no default pattern, neither alone
// nor in the address of a Bot API call, so every checkpoint let it through.

// telegramSecretPart is made up: 35 characters, as BotFather issues them.
const telegramSecretPart = "AAFakeTokenForTestsOnly_0123456-abc"

const telegramToken = "123456789:" + telegramSecretPart

func TestTelegramToken_IsRedacted_1404(t *testing.T) {
	if len(telegramSecretPart) != 35 {
		t.Fatalf("the sample's secret part has %d characters, want 35", len(telegramSecretPart))
	}
	d := newDefaultDetector(t)
	for name, tc := range map[string]struct{ body, want string }{
		"alone in prose":      {"use " + telegramToken + ", please", "use [REDACTED:telegram_bot_token], please"},
		"in a call's address": {`Post "https://api.telegram.org/bot` + telegramToken + `/sendMessage": EOF`, `Post "https://api.telegram.org/bot[REDACTED:telegram_bot_token]/sendMessage": EOF`},
		"in a file's address": {"https://api.telegram.org/file/bot" + telegramToken + "/voice/1.oga", "https://api.telegram.org/file/bot[REDACTED:telegram_bot_token]/voice/1.oga"},
		"address in a query":  {"?next=https%3A%2F%2Fapi.telegram.org%2Fbot" + strings.Replace(telegramToken, ":", "%3A", 1) + "%2FgetMe", "?next=https%3A%2F%2Fapi.telegram.org%2Fbot[REDACTED:telegram_bot_token]%2FgetMe"},
		"shortest bot number": {"123456:" + telegramSecretPart, "[REDACTED:telegram_bot_token]"},
		"ends with a dash":    {"123456789:" + telegramSecretPart[:34] + "-/getMe", "[REDACTED:telegram_bot_token]/getMe"},
		"after a label":       {"token=" + telegramToken + " x", "token=[REDACTED:telegram_bot_token] x"},
		"dash at the end":     {"123456789:" + telegramSecretPart[:34] + "-", "[REDACTED:telegram_bot_token]"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := string(Redact([]byte(tc.body), d.Scan([]byte(tc.body)))); got != tc.want {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
		})
	}
}

// Tool output is scanned as JSON text, where a line break before the token is
// the two characters \n: the letter n then touches the bot number.
func TestTelegramToken_InJSONText_1404(t *testing.T) {
	d := newDefaultDetector(t)
	raw, err := json.Marshal(map[string]string{"out": "the bot:\n" + telegramToken + "\nend"})
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]string
	if err := json.Unmarshal(Redact(raw, d.Scan(raw)), &back); err != nil {
		t.Fatalf("redaction broke the JSON: %v", err)
	}
	if want := "the bot:\n[REDACTED:telegram_bot_token]\nend"; back["out"] != want {
		t.Errorf("got %q, want %q", back["out"], want)
	}
}

// A label makes the generic rule match up to the colon. The part after it is the
// secret, so it must not survive when the two findings overlap.
func TestTelegramToken_OverlapsTheGenericRule_1404(t *testing.T) {
	d := newDefaultDetector(t)
	for _, body := range []string{
		"auth_token=bot" + telegramToken + "/getMe",
		"token=123456789012:" + telegramSecretPart,
		"token=https/api/bot" + telegramToken + "/getMe",
	} {
		if got := string(Redact([]byte(body), d.Scan([]byte(body)))); strings.Contains(got, telegramSecretPart[4:]) {
			t.Errorf("the secret part survived: %q", got)
		}
	}
}

func TestTelegramToken_LookAlikesAreKept_1404(t *testing.T) {
	d := newDefaultDetector(t)
	for name, body := range map[string]string{
		"time":                        "2026-12-25 21:46:15.134978537 started",
		"ratio":                       "scale 1920:1080, ratio 123456:654321",
		"short second part":           "chat 123456789:AAshort",
		"second part of 34":           "123456789:" + telegramSecretPart[:34],
		"second part of 36":           "123456789:" + telegramSecretPart + "x",
		"bot number too short":        "12345:" + telegramSecretPart,
		"address with a port":         "http://10.0.0.1:8080/Artifacts/of/the/last/weekly/run",
		"epoch and a slug":            "1766700000:weekly-cve-scan-for-all-the-servers",
		"epoch and a UUID":            "1766700000:a50e8400-e29b-41d4-a716-446655440000",
		"epoch and a SHA-1":           "1766700000:Aa39a3ee5e6b4b0d3255bfef95601890afd80709",
		"file, line and message":      "main.go:123456:Assignment to entry in nil map",
		"schema type of 35 letters":   `type="clm60133:AgencyIdentificationCodeContentType"`,
		"task id and a step":          "task_20261225224611:review",
		"record of numbers and names": `{"id":123456789,"name":"AAFakeTokenForTestsOnly"}`,
	} {
		t.Run(name, func(t *testing.T) {
			for _, f := range d.Scan([]byte(body)) {
				if f.Type == "telegram_bot_token" {
					t.Errorf("%q was taken for a Telegram token", f.Match)
				}
			}
		})
	}
}

// An installation with its own patterns gets the new default as well, and can
// turn it off by name. A pattern of its own with the same name is no conflict.
func TestTelegramToken_WithOwnPatterns_1404(t *testing.T) {
	count := func(disable []string, custom []Pattern) int {
		t.Helper()
		d, err := NewMultiDetector(Config{Patterns: EffectivePatterns(disable, custom)})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range d.Scan([]byte("use " + telegramToken + " here")) {
			if f.Type == "telegram_bot_token" {
				n++
			}
		}
		return n
	}
	if n := count(nil, []Pattern{{Name: "house_key", Regex: `HOUSE-[0-9]{8}`}}); n != 1 {
		t.Errorf("with an unrelated pattern of its own: %d findings, want 1", n)
	}
	if n := count(nil, []Pattern{{Name: "telegram_bot_token", Regex: `[0-9]+:AA[A-Za-z0-9_-]{33}`}}); n != 1 {
		t.Errorf("with a pattern of the same name: %d findings, want 1", n)
	}
	if n := count([]string{"telegram_bot_token"}, nil); n != 0 {
		t.Errorf("turned off by name: %d findings, want 0", n)
	}
}
