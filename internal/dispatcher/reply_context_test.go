package dispatcher

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/untrusted"
)

// GitHub #1484: the access report withholds what a chat turn quotes of somebody
// else. It recognises the text that ReplyContext writes.
func TestReplyContext_QuotationIsWithheldFromTheAccessReport(t *testing.T) {
	for author, withheld := range map[conversation.QuotedAuthor]bool{
		conversation.QuotedAuthor(0): true, conversation.QuotedAssistant: false, conversation.QuotedSpeaker: false,
	} {
		turn := "yes" + ReplyContext(conversation.ChannelMessage{
			Quoted: &conversation.Quoted{Text: "THE QUOTE", Author: author},
			About:  &conversation.AboutTask{TaskID: "t1", ProjectID: "p1"}})
		got := untrusted.WithholdQuoted(turn)
		if !strings.Contains(turn, "THE QUOTE") || strings.Contains(got, "THE QUOTE") == withheld || !strings.HasPrefix(got, "yes") || !strings.Contains(got, "about task t1") {
			t.Errorf("author %v: %q", author, got)
		}
	}
}
