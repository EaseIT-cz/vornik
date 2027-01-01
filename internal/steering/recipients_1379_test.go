package steering

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1379: the mission page says where a project's messages go. It asks the
// notifier that sends them, so the two cannot differ.
func TestOperatorAlert1379_RecipientsAreThoseItSendsTo(t *testing.T) {
	people := fakeRecipients{"p1": {"7", "8"}}
	n, chat := newOperatorAlertR(t, &fakeChannel{name: "telegram"}, people, OperatorAlertConfig{Channel: "telegram", Session: "555"}, true)
	channel, to := n.Recipients(t.Context(), "p1")
	assert.Equal(t, "telegram", channel)
	assert.Equal(t, []string{"7", "8"}, to)
	require.NoError(t, n.SendProjectOperator(t.Context(), "p1", "s", "b"))
	require.Len(t, chat.sent, 2)
	assert.Equal(t, to, []string{chat.sent[0].SessionID, chat.sent[1].SessionID}, "what is named is what is sent to")
	_, to = n.Recipients(t.Context(), "p2")
	assert.Equal(t, []string{"555"}, to, "nobody of the project: the fallback")

	mail, box := newOperatorAlertR(t, &fakeChannel{name: "email"}, nil, OperatorAlertConfig{Channel: "email", Session: "s", Address: "ops@example.com"}, true)
	_, to = mail.Recipients(t.Context(), "p1")
	assert.Equal(t, []string{"ops@example.com"}, to)
	require.NoError(t, mail.SendProjectOperator(t.Context(), "p1", "s", "b"))
	require.Len(t, box.sent, 1)
	assert.Equal(t, to[0], box.sent[0].ChannelSpecific["to"])

	for name, off := range map[string]*OperatorAlertNotifier{
		"switched off": NewOperatorAlert(fakeResolver{}, people, nil, "", OperatorAlertConfig{Channel: "telegram"}, false, n.logger),
		"not set":      nil,
	} {
		channel, to = off.Recipients(t.Context(), "p1")
		assert.Empty(t, channel, name)
		assert.Empty(t, to, name)
	}
	unplugged, _ := newOperatorAlertR(t, nil, people, OperatorAlertConfig{Channel: "telegram"}, true)
	channel, to = unplugged.Recipients(t.Context(), "p1")
	assert.Equal(t, "telegram", channel, "set, but the daemon has no such channel")
	assert.Empty(t, to)
}
