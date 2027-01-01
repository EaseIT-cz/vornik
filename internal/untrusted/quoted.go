package untrusted

import "strings"

// QuotedMessage labels the block with the message a chat turn replies to, and
// QuotedOther stands in the note before a message of a third person.
const (
	QuotedMessage = "quoted_message"
	QuotedOther   = "somebody else wrote"
)

// WithholdQuoted replaces the text of each message of a third person that a
// stored chat turn quotes. It is that person's, and does not belong in the
// report of the one who replied (Art 15(4), GitHub #1484). The stored text is shortened,
// so the block can end without its closing tag.
func WithholdQuoted(text string) string {
	open, _, _ := strings.Cut(WrapLabeled(QuotedMessage, ""), "\n")
	var b strings.Builder
	for {
		note := strings.Index(text, QuotedOther)
		if note < 0 {
			break
		}
		start := strings.Index(text[note:], open)
		if start < 0 {
			break
		}
		start += note
		b.WriteString(text[:start] + "[WITHHELD:" + QuotedMessage + "]")
		_, after, ok := strings.Cut(text[start:], closeTag)
		if !ok {
			return b.String()
		}
		text = after
	}
	return b.String() + text
}
