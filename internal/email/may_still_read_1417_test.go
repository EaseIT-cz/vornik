package email

// GitHub #1417: a notice and a reminder ask the mailbox, when they are sent,
// whether it still admits the person; and a file goes to the person it is for,
// not to any one address of the thread.

import (
	"context"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/conversation"
)

type recorder1417 struct{ to []string }

func (r *recorder1417) Send(_ context.Context, m SMTPSendRequest) error {
	r.to = append(r.to, m.To...)
	return nil
}
func (r *recorder1417) Close() error { return nil }

func mailbox1417(t *testing.T, smtp SMTPSender, allowed ...string) *Channel {
	t.Helper()
	ch, err := New(Config{IMAPHost: "imap.test", IMAPUsername: "u", IMAPPassword: "x", FromAddress: "bot@vornik.test",
		SMTPSender: smtp, SenderAllowlist: allowed, AttachmentProjectID: "p1", Logger: zerolog.Nop()})
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func TestMayStillRead1417(t *testing.T) {
	listed := mailbox1417(t, &recorder1417{}, "ann@example.com", "trusted.test")
	for person, want := range map[string]bool{
		"email:ann@example.com":  true,
		"email:Ann@Example.com":  true,
		"email:bob@trusted.test": true,
		"email:bob@example.com":  false,
		"email:":                 false,
	} {
		if got := conversation.MayStillRead(listed, "<root>", person, "p1"); got != want {
			t.Errorf("%s: %v, want %v", person, got, want)
		}
	}
	// A mailbox is one project's, and so is what its list is worth.
	for project, want := range map[string]bool{"": true, "p2": false} {
		if got := conversation.MayStillRead(listed, "<root>", "email:ann@example.com", project); got != want {
			t.Errorf("project %q: %v, want %v", project, got, want)
		}
	}
	if !conversation.MayStillRead(mailbox1417(t, &recorder1417{}), "<root>", "email:bob@example.com", "p1") {
		t.Error("a mailbox without a list admits everybody, as before")
	}
}

func TestSendFile1417_GoesToThePersonItIsFor(t *testing.T) {
	smtp := &recorder1417{}
	ch := mailbox1417(t, smtp)
	ch.SetThreadLookup(func(context.Context, string) (string, string) { return "newest@example.com", "Numbers" })
	for _, to := range []string{"ann@example.com", ""} {
		if _, err := ch.SendFile(context.Background(), "<root>", to, "a.csv", []byte("x"), "the file"); err != nil {
			t.Fatal(err)
		}
	}
	if len(smtp.to) != 2 || smtp.to[0] != "ann@example.com" || smtp.to[1] != "newest@example.com" {
		t.Fatalf("the files went to %v", smtp.to)
	}
}
