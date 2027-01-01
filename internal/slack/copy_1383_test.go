package slack

// GitHub #1383: Slack reads `&`, `<` and `>` as its own markup, so a password
// that holds one arrived changed. Found at: production (the operator). Read
// from the request that reaches a stand-in Slack.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"vornik.io/vornik/internal/aimark"
	"vornik.io/vornik/internal/codespan"
	"vornik.io/vornik/internal/conversation"
)

func TestSlackSend1383_CodeIsExact(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"special characters", "Password: `p<b>&_*~x`", "Password: `p&lt;b&gt;&amp;_*~x`"},
		{"no value looks like a mention", "`<!channel>` <!here>", "`&lt;!channel&gt;` <!here>"},
		{"a backtick in the value", "Password: " + codespan.Quote("a`<b"), "Password: ```\na`&lt;b\n```"},
		{"a block", "Key:\n```text\na<b\nc\n```", "Key:\n```\na&lt;b\nc\n```"},
		{"links outside code stay links", "<https://x.example/?a=1&b=2|open> *now* & here", "<https://x.example/?a=1&b=2|open> *now* & here"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vts := newSlackVoiceTestServer(t, "audio/mp4", nil)
			defer vts.Close()
			ch := newSlackVoiceChannel(t, vts, VoiceProviders{})
			ledger := &slackHashLedger{}
			ch.SetAIMarker(aimark.NewMarker(aimark.NewSigner(make([]byte, 32)), ledger, func() string { return "t" }, nil, nil))
			if _, err := ch.Send(context.Background(), conversation.ChannelMessage{SessionID: "T123/C_test#1700000010.000200", Text: tc.text,
				Buttons: [][]conversation.MessageButton{{{Label: "Yes", CallbackData: "y"}}}}); err != nil {
				t.Fatal(err)
			}
			var body chatPostMessageRequest
			if err := json.Unmarshal(vts.chatPostMessageBody, &body); err != nil {
				t.Fatal(err)
			}
			if body.Text != tc.want || body.Blocks[0].Text.Text != tc.want {
				t.Errorf("posted %q, block %q, want %q", body.Text, body.Blocks[0].Text.Text, tc.want)
			}
			sum := sha256.Sum256([]byte(body.Text))
			if !ledger.has(hex.EncodeToString(sum[:])) {
				t.Error("Art 50: the mark is not over the text as posted")
			}
		})
	}
}
