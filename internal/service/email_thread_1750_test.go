package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/dispatcher/dispatchertest"
	"vornik.io/vornik/internal/email"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1750, found at: review, observed at executor-e2e. A reply in a mail
// thread with two senders went to either of them, and a person who named a
// message id of a thread read its conversation. A real mailbox channel,
// receiver, dispatcher and chat audit run here; the mail servers are fakes and
// the model is scripted.

// mail1750 is both mail servers: a queue in, and what was sent.
type mail1750 struct {
	mu   sync.Mutex
	in   []email.RawMessage
	n    int
	sent []email.SMTPSendRequest
}

func (*mail1750) Connect(context.Context, email.IMAPDialConfig) error { return nil }
func (*mail1750) MarkSeen(context.Context, string) error              { return nil }
func (*mail1750) Close() error                                        { return nil }
func (m *mail1750) FetchUnseen(context.Context) ([]email.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	batch := m.in
	m.in = nil
	return batch, nil
}

func (m *mail1750) Send(_ context.Context, r email.SMTPSendRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, r)
	return nil
}

// rows1750 is the table of stored conversations, as Postgres keeps it: SQLite
// stores none.
type rows1750 struct {
	persistence.ChannelSessionRepository
	mu   sync.Mutex
	rows map[string]*row1446
}

func (r *rows1750) at(id string) *row1446 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rows[id] == nil {
		r.rows[id] = &row1446{}
	}
	return r.rows[id]
}

func (r *rows1750) Load(ctx context.Context, kind, id string) (*persistence.ChannelSession, error) {
	return r.at(id).Load(ctx, kind, id)
}
func (r *rows1750) Version(ctx context.Context, kind, id string) (bool, int64, error) {
	return r.at(id).Version(ctx, kind, id)
}
func (r *rows1750) SaveIfVersion(ctx context.Context, kind, id, project string, history []byte, v *int64) (int64, bool, error) {
	return r.at(id).SaveIfVersion(ctx, kind, id, project, history, v)
}
func (*rows1750) Fenced() bool { return true }

type world1750 struct {
	t     *testing.T
	db    *sql.DB
	repos *storage.Repositories
	mail  *mail1750
	model *model1473
	stop  context.CancelFunc
}

func newWorld1750(t *testing.T) *world1750 {
	db := sqlitetest.Memory(t)
	w := &world1750{t: t, db: db.DB, repos: &storage.Repositories{
		Tasks: sqlite.NewTaskRepository(db.DB), Executions: sqlite.NewExecutionRepository(db.DB),
		ChatAudit: sqlite.NewChatAuditRepository(db.DB), ChannelSessions: &rows1750{rows: map[string]*row1446{}},
	}}
	w.start()
	return w
}

// start is a daemon just started over what is stored.
func (w *world1750) start() {
	w.t.Helper()
	if w.stop != nil {
		w.stop()
	}
	w.mail, w.model = &mail1750{}, &model1473{}
	srv := httptest.NewServer(w.model)
	w.t.Cleanup(srv.Close)
	reg := registry.New()
	project := &registry.Project{ID: "alpha"}
	registry.SeedForTest(reg, map[string]*registry.Project{"alpha": project})
	c := &Container{Logger: zerolog.Nop(), Registry: reg, Config: &config.Config{}, repos: w.repos, DB: w.db,
		ChatClient: (&dispatchertest.StatusModel{URL: srv.URL}).Provider()}
	c.initDispatcher()
	require.NotNil(w.t, c.Dispatcher)
	ch, err := email.New(email.Config{IMAPHost: "imap.test", IMAPUsername: "bot@example.com", IMAPPassword: "x", FromAddress: "bot@example.com",
		IMAPClient: w.mail, SMTPSender: w.mail, SenderAllowlist: []string{"example.com"}, PollInterval: 5 * time.Millisecond, Logger: zerolog.Nop()})
	require.NoError(w.t, err)
	ch.SetThreadLookup(c.emailThread)
	ch.SetThreadMembers(c.emailThreadMembers("alpha"))
	store := newEmailSessionStore(reg, "alpha", ch)
	store.SetPersister(c.channelSessionPersister("email"))
	ctx, cancel := context.WithCancel(context.Background())
	w.stop = cancel
	w.t.Cleanup(cancel)
	go func() {
		_ = ch.Start(ctx, &dispatcher.ChannelReceiver{Channel: ch, Agent: c.Dispatcher, Sessions: store})
	}()
}

// send delivers a mail and returns who was answered, and all that the model
// read for the answer. headers are more header lines.
func (w *world1750) send(from, id, text string, headers ...string) (to, read string) {
	w.t.Helper()
	w.mail.mu.Lock()
	w.mail.n++
	before := len(w.mail.sent)
	raw := fmt.Sprintf("From: %s@example.com\r\nSubject: s\r\n", from)
	if id != "" {
		raw += "Message-ID: <" + id + ">\r\n"
	}
	for _, h := range headers {
		raw += h + "\r\n"
	}
	w.mail.in = append(w.mail.in, email.RawMessage{UID: fmt.Sprint(w.mail.n), Body: []byte(raw + "Content-Type: text/plain\r\n\r\n" + text + "\r\n")})
	w.mail.mu.Unlock()
	require.Eventually(w.t, func() bool {
		w.mail.mu.Lock()
		defer w.mail.mu.Unlock()
		return len(w.mail.sent) > before
	}, 20*time.Second, time.Millisecond, "the mail of %s is answered", from)
	w.mail.mu.Lock()
	defer w.mail.mu.Unlock()
	w.model.mu.Lock()
	defer w.model.mu.Unlock()
	body, err := json.Marshal(w.model.reqs[len(w.model.reqs)-1].Messages)
	require.NoError(w.t, err)
	return strings.Join(w.mail.sent[before].To, ","), string(body)
}

const (
	secret1750 = "SECRET-OF-THE-THREAD"
	root1750   = "References: <root@example.com>"
	cc1750     = "Cc: Cyril <Cyril@example.com>"
)

func TestEmailThread1750_AReplyGoesToTheOneItAnswers(t *testing.T) {
	w := newWorld1750(t)
	to, _ := w.send("ann", "root@example.com", secret1750, "To: bot@example.com", cc1750)
	require.Equal(t, "ann@example.com", to)
	for i := 0; i < 50; i++ {
		to, read := w.send("cyril", fmt.Sprintf("c%d@example.com", i), "and?", root1750)
		require.Equal(t, "cyril@example.com", to)
		if i == 0 {
			require.Contains(t, read, secret1750, "a person in Cc joins the conversation")
		}
		to, _ = w.send("ann", fmt.Sprintf("a%d@example.com", i), "and?", root1750)
		require.Equal(t, "ann@example.com", to)
	}
}

func TestEmailThread1750_AStrangerStartsTheirOwn(t *testing.T) {
	for name, tc := range map[string]struct{ id, header string }{
		"references":               {"m1@example.com", root1750},
		"in reply to":              {"m1@example.com", "In-Reply-To: <root@example.com>"},
		"the thread in the middle": {"m1@example.com", "References: <other@example.com> <root@example.com>"},
		"its own id is the thread": {"root@example.com", "X-A: b"},
		"no id":                    {"", root1750},
	} {
		for _, restarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, restarted %v", name, restarted), func(t *testing.T) {
				w := newWorld1750(t)
				w.send("ann", "root@example.com", secret1750, "To: bot@example.com")
				if restarted {
					require.Eventually(t, func() bool { // the turn is stored after its answer is sent
						_, err := w.repos.ChannelSessions.Load(context.Background(), "email", "root@example.com")
						return err == nil
					}, 20*time.Second, time.Millisecond)
					w.start()
				}
				to, read := w.send("eve", tc.id, "what was said", tc.header, "Cc: eve@example.com")
				require.Equal(t, "eve@example.com", to)
				require.NotContains(t, read, secret1750)
				// Asking again does not help, and the first person goes on.
				_, read = w.send("eve", "m2@example.com", "and now", tc.header)
				require.NotContains(t, read, secret1750)
				to, read = w.send("ann", "a2@example.com", "go on", root1750)
				require.Equal(t, "ann@example.com", to)
				require.NotContains(t, read, "what was said")
				require.Contains(t, read, secret1750, "the first person's conversation goes on")
			})
		}
	}
}

func TestEmailThread1750_TheirOwnConversationGoesOn(t *testing.T) {
	w := newWorld1750(t)
	w.send("ann", "root@example.com", secret1750)
	w.send("eve", "m1@example.com", "remember the number 4711", root1750)
	_, read := w.send("eve", "m2@example.com", "which number", root1750+" <m1@example.com>")
	require.Contains(t, read, "4711")
	require.NotContains(t, read, secret1750)
	// Two mails without an id are two conversations.
	w.send("eve", "", "NO-ID")
	_, read = w.send("ann", "", "hello")
	require.NotContains(t, read, "NO-ID")
}
