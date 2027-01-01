package telegram

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"vornik.io/vornik/internal/codespan"
)

// richtext.go: marks what a person copies out of a bot message (GitHub #1383;
// conversation-channel design, "a value to copy is sent as code"). Telegram
// shows a code entity in monospace and copies it with one tap.
//
//   - A `backtick` span or a fenced block becomes a code entity, in every
//     message. Rendering runs after the outbound redactor, where a path has
//     one, so it never weakens it.
//   - A recognised bot command (/status <id>, /tasks, ...) becomes one in the
//     bot's own messages, so it can be copied and sent again.
//
// The message goes out as plain text with a list of entities, not as HTML:
// nothing is escaped, so the value arrives unchanged, and the text Telegram
// receives is the text the person reads (which the Art 50 ledger hashes).

// botCommands is the recognised slash-command set. Only these are wrapped, so
// a filesystem path like /tmp/x or an "and/or" is never mistaken for a command.
var botCommands = map[string]bool{
	"help": true, "inbox": true, "new": true, "project": true, "reset": true,
	"start": true, "autopilot": true, "cancel": true, "context": true,
	"files": true, "forget": true, "health": true, "link": true, "load": true, "pin": true, "retry": true,
	"save": true, "search": true, "status": true, "summarize": true,
	"tasks": true, "undo": true, "verbose": true,
}

// commandRE matches "/word" optionally followed by one ID-like argument token,
// so "/status task_123" is wrapped whole (copy → resend as-is). The argument
// must contain a digit, underscore, or colon so an ordinary following word
// ("/tasks for the list") is not swallowed as an argument.
var commandRE = regexp.MustCompile(`/([a-z_]+)(?: [A-Za-z.-]*[0-9_:][A-Za-z0-9._:-]*)?`)

// maxTelegramText is Telegram's limit for one message. Counted in bytes, which
// is never more characters than Telegram counts.
const maxTelegramText = 4096

// messageEntity is Telegram's MessageEntity: offset and length are in UTF-16
// code units.
type messageEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`

	start int // byte offset in the text, for cutText
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r > 0xFFFF {
			n++
		}
	}
	return n
}

// entityText builds a text and its entities.
type entityText struct {
	b        strings.Builder
	units    int
	entities []messageEntity
}

func (e *entityText) add(s, entity string) {
	n := utf16Len(s)
	if entity != "" {
		e.entities = append(e.entities, messageEntity{Type: entity, Offset: e.units, Length: n, start: e.b.Len()})
	}
	e.b.WriteString(s)
	e.units += n
}

// addPlain adds text outside code. A value after its label becomes code,
// and with commands, so do the bot commands.
func (e *entityText) addPlain(s string, commands bool) {
	last := 0
	for _, loc := range labelledValues(s) {
		e.addCommands(s[last:loc[0]], commands)
		e.add(s[loc[0]:loc[1]], "code")
		last = loc[1]
	}
	e.addCommands(s[last:], commands)
}

func (e *entityText) addCommands(s string, commands bool) {
	last := 0
	if commands {
		for _, loc := range commandRE.FindAllStringSubmatchIndex(s, -1) {
			if botCommands[s[loc[2]:loc[3]]] {
				e.add(s[last:loc[0]], "")
				e.add(s[loc[0]:loc[1]], "code")
				last = loc[1]
			}
		}
	}
	e.add(s[last:], "")
}

// copyLabelRE matches the label of a value to copy and what follows it on the
// line: "Password: x", "- **Access code:** x", "| PIN | x |". The groups are
// the label, the separator and the value.
var copyLabelRE = regexp.MustCompile(`(?i)(password|passcode|passwort|heslo|\bpin|\b(?:access|one-time|verification|security|login|pairing|invite)[ -]code|passphrase|\btoken|\bkey)\*{0,2}[ \t]*([:|])\*{0,2}[ \t]*(\S+)`)

// labelledValues returns the byte ranges of the values that s names without
// backticks: a model does not always write them. It only marks the value and
// never changes the text, so a wrong guess costs a monospaced word. A plain
// lower-case word ("password: required"), a link and a redaction marker are
// left alone.
func labelledValues(s string) [][2]int {
	var out [][2]int
	for _, loc := range copyLabelRE.FindAllStringSubmatchIndex(s, -1) {
		label, start, v := strings.ToLower(s[loc[2]:loc[3]]), loc[6], s[loc[6]:loc[7]]
		if s[loc[4]:loc[5]] == "|" {
			v = strings.TrimRight(v, "|")
		}
		v = strings.TrimRight(v, ".,;")
		// "**Password: x**": the bold opened before the label ends after x.
		line := s[strings.LastIndexByte(s[:start], '\n')+1 : start]
		if strings.Count(line, "**")%2 == 1 && strings.HasSuffix(v, "**") {
			v = strings.TrimRight(v[:len(v)-2], ".,;")
		}
		for _, q := range []string{"**", "*", `"`, "'"} {
			if len(v) > 2*len(q) && strings.HasPrefix(v, q) && strings.HasSuffix(v, q) {
				start, v = start+len(q), v[len(q):len(v)-len(q)]
			}
		}
		rest, _, _ := strings.Cut(s[loc[7]:], "\n")
		if looksCopied(label, v, strings.TrimSpace(rest)) {
			out = append(out, [2]int{start, start + len(v)})
		}
	}
	return out
}

// looksCopied tells a value to copy from an ordinary word after label. rest is
// what follows it on the line.
func looksCopied(label, v, rest string) bool {
	if strings.Contains(v, "://") || strings.Contains(v, "[REDACTED") {
		return false
	}
	has := func(f func(rune) bool) bool { return strings.ContainsFunc(v, f) }
	switch label {
	case "token", "key", "passphrase":
		// These also begin sentences, and a value of several words must not
		// be offered in part: the value ends the line, and mixes letters and
		// digits.
		return len(v) >= 8 && has(unicode.IsDigit) && has(unicode.IsLetter) && strings.Trim(rest, "|") == ""
	}
	if !has(func(r rune) bool { return !unicode.IsDigit(r) }) {
		return len(v) >= 4 // a PIN or a numeric code
	}
	return len(v) >= 6 && strings.ContainsFunc(v[1:], func(r rune) bool { return !unicode.IsLower(r) })
}

// renderText returns text as Telegram shows it, without the backticks, and the
// entities that mark its code.
func renderText(text string, commands bool) (string, []messageEntity) {
	var e entityText
	last := 0
	for _, r := range codespan.Find(text) {
		e.addPlain(text[last:r.Start], commands)
		kind := "code"
		if r.Block {
			kind = "pre"
		}
		e.add(r.Value, kind)
		last = r.End
	}
	e.addPlain(text[last:], commands)
	return e.b.String(), e.entities
}

// cutText shortens a rendered text to Telegram's limit. It never cuts inside a
// character, and never leaves part of a value marked as code: an inline value
// that does not fit is left out whole, a long block becomes ordinary text.
func cutText(text string, entities []messageEntity) (string, []messageEntity) {
	if len(text) <= maxTelegramText {
		return text, entities
	}
	cut := maxTelegramText - len("...")
	for !utf8.RuneStart(text[cut]) {
		cut--
	}
	units := utf16Len(text[:cut])
	for i, e := range entities {
		if e.Offset+e.Length <= units {
			continue
		}
		if e.Type == "code" && e.start > 0 {
			cut = min(cut, e.start)
		}
		entities = entities[:i]
		break
	}
	return text[:cut] + "...", entities
}

// editText is what an edit sends for text: rendered, then cut to the limit.
func editText(text string) (string, []messageEntity) {
	return cutText(renderText(text, false))
}

// refusedEntities reports whether Telegram refused a message for its
// formatting ("can't parse entities", ENTITY_BOUNDS_INVALID, ...). It is then
// sent again without, so that the person still gets the text.
func refusedEntities(ok bool, description string) bool {
	return !ok && strings.Contains(strings.ToLower(description), "entit")
}
