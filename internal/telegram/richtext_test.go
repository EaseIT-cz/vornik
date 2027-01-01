package telegram

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

// codeIn reads what entities mark, the way Telegram does: in UTF-16 units.
func codeIn(text string, entities []messageEntity) []string {
	units := utf16.Encode([]rune(text))
	var out []string
	for _, e := range entities {
		if e.Offset < 0 || e.Length <= 0 || e.Offset+e.Length > len(units) {
			out = append(out, "OUT OF BOUNDS")
			continue
		}
		out = append(out, string(utf16.Decode(units[e.Offset:e.Offset+e.Length])))
	}
	return out
}

func TestRenderText(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
		commands       bool
		code           []string
	}{
		{name: "plain message untouched", in: "Your task is running.", want: "Your task is running.", commands: true},
		{name: "bot command", in: "Check /tasks for the list.", want: "Check /tasks for the list.", commands: true, code: []string{"/tasks"}},
		{name: "command with id argument whole", in: "Poll it with /status task_123 anytime.", want: "Poll it with /status task_123 anytime.", commands: true, code: []string{"/status task_123"}},
		{name: "command in an answer stays tappable", in: "Check /tasks for the list.", want: "Check /tasks for the list."},
		{name: "backtick span", in: "Viewing password: `hunter2-xY9`", want: "Viewing password: hunter2-xY9", code: []string{"hunter2-xY9"}},
		{name: "file path is no command", in: "Wrote it to /tmp/out.txt on disk.", want: "Wrote it to /tmp/out.txt on disk.", commands: true},
		{name: "special characters are not escaped", in: "Run /status <id> to check A&B.", want: "Run /status <id> to check A&B.", commands: true, code: []string{"/status"}},
		{name: "command inside a span once", in: "Type `/status abc` here.", want: "Type /status abc here.", commands: true, code: []string{"/status abc"}},
		{name: "offsets count UTF-16 units", in: "🔑 žluť: `a<b>&_*c` and `🔑x`", want: "🔑 žluť: a<b>&_*c and 🔑x", code: []string{"a<b>&_*c", "🔑x"}},
		{name: "password with signs", in: "Password: Ab<1>&_*!", want: "Password: Ab<1>&_*!", code: []string{"Ab<1>&_*!"}},
		{name: "password that ends in stars", in: "Password: abc-12**", want: "Password: abc-12**", code: []string{"abc-12**"}},
		{name: "password in quotes", in: `Heslo: "🔑žluť-9".`, want: `Heslo: "🔑žluť-9".`, code: []string{"🔑žluť-9"}},
		{name: "password in backticks once", in: "Password: `abc-123`", want: "Password: abc-123", code: []string{"abc-123"}},
		{name: "a word is no password", in: "Password: required\n| Password | Link |", want: "Password: required\n| Password | Link |"},
		{name: "a link is no password", in: "Reset password: https://x.test/r9", want: "Reset password: https://x.test/r9"},
		{name: "PIN", in: "PIN: 4829. Keep it.", want: "PIN: 4829. Keep it.", code: []string{"4829"}},
		{name: "access code in a table", in: "| Access code | K7QM-2291 |", want: "| Access code | K7QM-2291 |", code: []string{"K7QM-2291"}},
		{name: "one-time code", in: "Your one-time code: 482913 is valid for 5 minutes", want: "Your one-time code: 482913 is valid for 5 minutes", code: []string{"482913"}},
		{name: "token and API key", in: "Token: tk_9aF3xQ72\n- **API key**: 8f3e-11ab", want: "Token: tk_9aF3xQ72\n- **API key**: 8f3e-11ab", code: []string{"tk_9aF3xQ72", "8f3e-11ab"}},
		{name: "ordinary key and token lines", in: "Key: improve sales\nToken: none\nKey: Q3-2027 revenue up 12%\nTokens: 128000abc\nMonkey: George99", want: "Key: improve sales\nToken: none\nKey: Q3-2027 revenue up 12%\nTokens: 128000abc\nMonkey: George99"},
		{name: "ordinary PIN and code lines", in: "PIN: required\nPIN: 12\nError code: ERR_1234\nOpinion: Good4you", want: "PIN: required\nPIN: 12\nError code: ERR_1234\nOpinion: Good4you"},
		{name: "a value of several words is not offered in part", in: "Public key: ssh-ed25519 AAAAC3Nz9\nPassphrase: Tr0ub4dor and 3", want: "Public key: ssh-ed25519 AAAAC3Nz9\nPassphrase: Tr0ub4dor and 3"},
		{name: "a redaction marker is no password", in: "Password: [REDACTED:generic_kv]", want: "Password: [REDACTED:generic_kv]"},
		{name: "fenced block", in: "Key:\n```text\nline1\nline2\n```\nDone.", want: "Key:\nline1\nline2\nDone.", code: []string{"line1\nline2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, entities := renderText(tc.in, tc.commands)
			if got != tc.want {
				t.Errorf("text %q, want %q", got, tc.want)
			}
			if code := codeIn(got, entities); !reflect.DeepEqual(code, tc.code) {
				t.Errorf("code %q, want %q", code, tc.code)
			}
		})
	}
}

// A cut never splits a character and never offers half a value for copying.
func TestCutText1383(t *testing.T) {
	const value = "s3cret-value-that-crosses"
	for _, pad := range []int{4060, 4080, 4085, 4092, 4093, 4094, 4200} {
		text, entities := editText("`first` " + strings.Repeat("x", pad-8) + "`" + value + "`" + strings.Repeat("ž", 200))
		if len(text) > maxTelegramText || !utf8.ValidString(text) || !strings.HasSuffix(text, "...") {
			t.Errorf("pad %d: %d bytes, valid %v", pad, len(text), utf8.ValidString(text))
		}
		for _, c := range codeIn(text, entities) {
			if c != "first" && c != value {
				t.Errorf("pad %d: %q is marked as code", pad, c)
			}
		}
		if len(entities) == 1 && strings.Contains(text, "s3c") {
			t.Errorf("pad %d: part of the value is left as text", pad)
		}
	}
	text, entities := editText("```\n" + strings.Repeat("line\n", 1000) + "```")
	if len(text) != maxTelegramText || len(entities) != 0 {
		t.Errorf("long block: %d bytes, entities %v", len(text), entities)
	}
}
