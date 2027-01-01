package service

// GitHub #1354: a person who works with Vornik by e-mail got no outcome when
// the daemon had restarted since their message, or when a second project also
// has a mailbox: the channel knows only the threads it received a message in
// since its start, and the first mailbox was used for every thread.
//
// Found at: review. A user sees it in the mail, so this drives the real Execute
// loop and the real e-mail channels; only the SMTP connection is a recorder.

import (
	"bytes"
	"context"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/email"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// smtp1354 keeps what one mailbox sent.
type smtp1354 struct {
	w    *wire1250
	from string
}

func (s smtp1354) Send(_ context.Context, r email.SMTPSendRequest) error {
	place := "email"
	if s.from != "p1@vornik.test" {
		place = "wrong mailbox"
	}
	s.w.add(place, string(r.Payload))
	return nil
}

func (smtp1354) Close() error { return nil }

// wireMail1354 gives the container two mailboxes that have received nothing
// since the start; the thread belongs to the second.
func wireMail1354(t *testing.T, c *Container, w *wire1250) {
	t.Helper()
	for _, id := range []string{"other", "p1"} {
		from := id + "@vornik.test"
		ch, err := email.New(email.Config{IMAPHost: "imap.test", IMAPUsername: from, IMAPPassword: "x",
			FromAddress: from, SMTPSender: smtp1354{w, from}, AttachmentProjectID: id, Logger: zerolog.Nop()})
		require.NoError(t, err)
		ch.SetThreadLookup(c.emailThread)
		c.EmailChannels = append(c.EmailChannels, ch)
		c.EmailProjects = append(c.EmailProjects, &registry.Project{ID: id})
	}
}

func TestEmailOutcome_1354_ReachesTheThreadAfterARestart(t *testing.T) {
	d := start1250(t, "email:<root@example.com>")
	d.rt.result = `{"outcome":"closure_request","closure_request":{"summary":"Ordered."}}`
	d.run(persistence.TaskStatusCompleted)

	require.Empty(t, d.w.at("wrong mailbox"))
	sent := d.w.at("email")
	require.Len(t, sent, 1, "the person hears the outcome, once")
	m, err := mail.ReadMessage(bytes.NewReader([]byte(sent[0])))
	require.NoError(t, err)
	require.Equal(t, "ann@example.com", strings.Trim(m.Header.Get("To"), "<>"))
	require.Equal(t, "Re: Blinds", m.Header.Get("Subject"))
	require.Contains(t, m.Header.Get("References"), "root@example.com")
	require.Contains(t, m.Header.Get("In-Reply-To"), "root@example.com")
	require.Contains(t, sent[0], "Finished")
}

// A reminder and a file name only the thread, so the mailbox and the recipient
// both come from the stored turn.
func TestEmailOutcome_1354_AThreadIsFoundWithoutAnAddress(t *testing.T) {
	d := start1250(t, "email:<root@example.com>")
	// The newest sender counts, and a reply's subject gets no second "Re:". The
	// daemon's own turn, newer still, has no sender.
	for i, turn := range []persistence.ChatAuditEntry{
		{ID: "older", UserID: "email:old@example.com", UserMessage: "From: old@example.com\nSubject: Old\n\nx"},
		{ID: "newer", UserID: "email:bob@example.com", UserMessage: "From: bob@example.com\nSubject: Re: Blinds\n\nx"},
		{ID: "daemon"},
	} {
		turn.ChatID, turn.ProjectID = "email:<root@example.com>", "p1"
		turn.Timestamp = time.Now().UTC().Add([]time.Duration{-time.Hour, time.Hour, 2 * time.Hour}[i])
		require.NoError(t, d.c.repos.ChatAudit.Insert(context.Background(), &turn))
	}
	sender := (&containerReminderFileSenderResolver{c: d.c}).ResolveReminderFileSender("email", "<root@example.com>", "")
	require.NotNil(t, sender)
	require.NoError(t, sender.SendArtifactFile(context.Background(), "plan.txt", strings.NewReader("x"), "the plan"))
	require.Empty(t, d.w.at("wrong mailbox"))
	sent := d.w.at("email")
	require.Len(t, sent, 1)
	m, err := mail.ReadMessage(strings.NewReader(sent[0]))
	require.NoError(t, err)
	require.Equal(t, "bob@example.com", strings.Trim(m.Header.Get("To"), "<>"))
	require.Equal(t, "Re: Blinds", m.Header.Get("Subject"))

	// A thread nobody wrote in is still refused, not sent to somebody.
	sender = (&containerReminderFileSenderResolver{c: d.c}).ResolveReminderFileSender("email", "<other@example.com>", "")
	require.ErrorIs(t, sender.SendArtifactFile(context.Background(), "plan.txt", strings.NewReader("x"), ""), email.ErrUnknownSession)
}
