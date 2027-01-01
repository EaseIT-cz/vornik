package steering

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// ChoicePrefix is the namespace of an option button's value.
const ChoicePrefix = "steer:c:"

// OlderQuestion answers a tap or a reply on a question that a newer one has
// replaced.
const OlderQuestion = "This task has asked a newer question since. Nothing was recorded; answer the newest one."

// maxCallbackBytes is Telegram's cap on a button's value.
const maxCallbackBytes = 64

// Choice is what an option button carries: the task, the option's index, and
// a tag of the question it belongs to (GitHub #1326). The tag is the end of
// the checkpoint id, because Telegram's 64 bytes do not hold a second id.
type Choice struct {
	TaskID string
	Option int
	tag    string
}

func questionTag(checkpointID string) string {
	return checkpointID[max(0, len(checkpointID)-8):]
}

// EncodeChoice writes a button's value, `steer:c:<task>:<option>:<tag>`. A
// task id too long for the tag gets a value without it, which answers the open
// question as before. ok is false when even that does not fit.
func EncodeChoice(taskID, checkpointID string, option int) (value string, ok bool) {
	short := fmt.Sprintf("%s%s:%d", ChoicePrefix, taskID, option)
	if tag := questionTag(checkpointID); tag != "" && !strings.Contains(tag, ":") {
		if full := short + ":" + tag; len(full) <= maxCallbackBytes {
			return full, true
		}
	}
	return short, len(short) <= maxCallbackBytes
}

// ParseChoice reads the part of a button's value after ChoicePrefix, with or
// without the tag: a button sent before the tag existed still works.
func ParseChoice(payload string) (Choice, bool) {
	parts := strings.Split(payload, ":")
	if len(parts) < 2 || len(parts) > 3 || parts[0] == "" {
		return Choice{}, false
	}
	option, err := strconv.ParseUint(parts[1], 10, 16)
	if err != nil {
		return Choice{}, false
	}
	c := Choice{TaskID: strings.TrimSpace(parts[0]), Option: int(option)}
	if len(parts) == 3 {
		if c.tag = parts[2]; c.tag == "" {
			return Choice{}, false
		}
	}
	return c, c.TaskID != ""
}

// IsFor reports whether the button belongs to this question. One without a tag
// cannot tell, and passes.
func (c Choice) IsFor(checkpointID string) bool {
	return c.tag == "" || c.tag == questionTag(checkpointID)
}

// ExactChoice returns the id of the option whose id or label is the whole text
// (any case), "" for none. meta is the question's stored metadata.
func ExactChoice(meta []byte, text string) string {
	return choose(meta, func(id, label string) bool {
		text := strings.TrimSpace(text)
		return strings.EqualFold(id, text) || strings.EqualFold(label, text)
	})
}

// MatchChoice is ExactChoice, else the one option whose id or label stands in the
// text as whole words: "no" is not in "not sure". When two options do, the text
// names none of them for certain and nothing is matched.
func MatchChoice(meta []byte, text string) string {
	if id := ExactChoice(meta, text); id != "" {
		return id
	}
	in := words(text)
	return choose(meta, func(id, label string) bool { return hasWords(in, words(id)) || hasWords(in, words(label)) })
}

// words is text in lower case, one space before, between and after its words.
func words(text string) string {
	return " " + strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsNumber(r)
	}), " ") + " "
}

func hasWords(in, sought string) bool {
	return strings.TrimSpace(sought) != "" && strings.Contains(in, sought)
}

// choose is the id of the one option that is meant, "" for none or several.
func choose(meta []byte, is func(id, label string) bool) string {
	var m checkpointMeta
	if json.Unmarshal(meta, &m) != nil {
		return ""
	}
	found := ""
	for _, o := range m.Options {
		if o.ID == "" || !is(o.ID, o.Label) {
			continue
		}
		if found != "" {
			return ""
		}
		found = o.ID
	}
	return found
}
