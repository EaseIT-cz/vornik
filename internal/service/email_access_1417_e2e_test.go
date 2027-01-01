package service

// GitHub #1417: #1406 made a finished task's notice ask again whether the
// person has access, on Telegram and Slack. On e-mail it did not, so a person
// taken off the mailbox's sender_allowlist still got the result.
//
// Found at: review. A user sees it in the mail, so this drives the real Execute
// loop and a real e-mail channel; only the SMTP connection is a recorder.

import (
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/email"
	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

func TestEmailNotice1417_ARemovedSenderGetsNoResult(t *testing.T) {
	for name, tc := range map[string]struct {
		listed, mailboxOf string
		want              int
	}{
		"still on the list":                   {"ann@example.com", "p1", 1},
		"taken off the list":                  {"bob@example.com", "p1", 0},
		"on the list of another project only": {"ann@example.com", "p2", 0}, // p1 has no mailbox now
	} {
		t.Run(name, func(t *testing.T) {
			// ann@example.com asked for the task (start1250).
			w := &wire1250{sent: map[string][]string{}}
			d := start1250(t, "email:<root@example.com>", func(c *Container) []executor.Option {
				from := "p1@vornik.test"
				ch, err := email.New(email.Config{IMAPHost: "imap.test", IMAPUsername: from, IMAPPassword: "x", FromAddress: from,
					SMTPSender: smtp1354{w, from}, SenderAllowlist: []string{tc.listed}, AttachmentProjectID: tc.mailboxOf, Logger: zerolog.Nop()})
				require.NoError(t, err)
				ch.SetThreadLookup(c.emailThread)
				c.EmailChannels, c.EmailProjects = []*email.Channel{ch}, []*registry.Project{{ID: tc.mailboxOf}}
				return nil
			})
			d.rt.result = `{"outcome":"closure_request","closure_request":{"summary":"Ordered."}}`
			d.run(persistence.TaskStatusCompleted)
			require.Len(t, w.at("email"), tc.want)
		})
	}
}
