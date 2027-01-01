package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/sessionstore"
	"vornik.io/vornik/internal/webchat"
)

// GitHub #1416, found at: production level (reading the code). The chat cookie
// outlived the sign-in and the history was keyed by the cookie alone, so the
// next person on a shared browser read the chat of the person before.

const cookie1416 = "cookie-1416"

// sessionRows1416 is the stored chats, as Postgres keeps them.
type sessionRows1416 struct {
	mu   sync.Mutex
	next int64
	rows map[string]*persistence.ChannelSession
}

func (f *sessionRows1416) Load(_ context.Context, _, id string) (*persistence.ChannelSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if row, ok := f.rows[id]; ok {
		cp := *row
		return &cp, nil
	}
	return nil, persistence.ErrNotFound
}

func (f *sessionRows1416) Version(ctx context.Context, kind, id string) (bool, int64, error) {
	row, err := f.Load(ctx, kind, id)
	if err != nil {
		return false, 0, nil
	}
	return true, row.Version, nil
}

func (f *sessionRows1416) SaveIfVersion(_ context.Context, kind, id, project string, history []byte, expect *int64) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, exists := f.rows[id]
	if (expect == nil) == exists || (expect != nil && cur.Version != *expect) {
		return 0, false, nil
	}
	f.next++
	f.rows[id] = &persistence.ChannelSession{Kind: kind, SessionID: id, ActiveProject: project, History: history, UpdatedAt: time.Now(), Version: f.next}
	return f.next, true, nil
}

func (f *sessionRows1416) Rename(_ context.Context, _, from, to string, version int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[from]
	if _, taken := f.rows[to]; !ok || taken || row.Version != version {
		return false, nil
	}
	delete(f.rows, from)
	f.next++
	row.SessionID, row.Version = to, f.next
	f.rows[to] = row
	return true, nil
}

func (f *sessionRows1416) Fenced() bool { return true }

func (f *sessionRows1416) Delete(_ context.Context, _, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, id)
	return nil
}

func (f *sessionRows1416) ListByPrefix(context.Context, string, string, int) ([]*persistence.ChannelSession, error) {
	return nil, nil
}

// people1416 is the accounts of the installation.
type people1416 struct {
	persistence.IdentityRepository
	n int
}

func (p people1416) ListUsers(context.Context) ([]persistence.UserAdminView, error) {
	return make([]persistence.UserAdminView, p.n), nil
}

type chat1416 struct {
	*Server
	rows  *sessionRows1416
	model *stubChatDispatcher
}

func newChat1416(t *testing.T, accounts int) *chat1416 {
	t.Helper()
	s, model := chatTestServer(t, "the answer")
	rows := &sessionRows1416{rows: map[string]*persistence.ChannelSession{}}
	s.chatSessionPersister = sessionstore.New(rows, "webchat", zerolog.Nop())
	s.identityRepo = people1416{n: accounts}
	return &chat1416{Server: s, rows: rows, model: model}
}

// before stores a chat as the version before #1416 did, last written at.
func (c *chat1416) before(t *testing.T, view string, at time.Time, msgs ...chat.Message) {
	t.Helper()
	raw, err := json.Marshal(msgs)
	require.NoError(t, err)
	c.rows.next++
	id := view + ":" + cookie1416
	c.rows.rows[id] = &persistence.ChannelSession{Kind: "webchat", SessionID: id, ActiveProject: "p1", History: raw, UpdatedAt: at, Version: c.rows.next}
}

// person1416 is a signed-in person as the session backend resolves them.
type person1416 struct {
	id, role string
	since    time.Time
}

func (person1416) Name() string { return "session" }

func (p person1416) Authenticate(context.Context, auth.Credential) (*auth.Identity, error) {
	return &auth.Identity{Backend: "session", Subject: "user:" + p.id, Projects: []string{"p1"}, IssuedAt: p.since,
		Extra: map[string]any{auth.ExtraSessionRole: p.role, auth.ExtraSessionUserID: p.id, auth.ExtraSessionID: "s-" + p.id}}, nil
}

// do sends the request through the authentication and the console's router,
// from the browser that holds the chat cookie.
func (c *chat1416) do(t *testing.T, method, path string, form url.Values, p person1416, cookie string) string {
	t.Helper()
	r := httptest.NewRequest(method, "/ui/projects/p1/chat"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: "vornik_session", Value: "session"})
	r.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("session"))
	r.AddCookie(&http.Cookie{Name: chatSessionCookie, Value: cookie})
	rec := httptest.NewRecorder()
	api.AuthMiddleware(api.AuthConfig{Enabled: true, SessionBackend: p})(http.StripPrefix("/ui", c.Handler())).ServeHTTP(rec, r)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	return rec.Body.String()
}

func (c *chat1416) page(t *testing.T, p person1416, cookie string) string {
	return c.do(t, http.MethodGet, "", nil, p, cookie)
}

func TestWebChat1416_TheNextPersonDoesNotSeeTheChat(t *testing.T) {
	for _, role := range []string{auth.RoleUser, auth.RoleAdmin} {
		t.Run(role, func(t *testing.T) {
			c := newChat1416(t, 2)
			a, b := person1416{"user_a", role, time.Now()}, person1416{"user_b", role, time.Now()}
			c.do(t, http.MethodPost, "/messages", url.Values{"prompt": {"my-private-question"}}, a, cookie1416)
			require.Contains(t, c.page(t, a, cookie1416), "my-private-question")

			own := webchat.HistoryKey(role == auth.RoleAdmin, "user_a", "p1", cookie1416)
			require.NoError(t, c.DeliverWebChatNotice(context.Background(), own, "the notice of user_a"))

			// The next person on this browser, also with a cookie made to
			// spell the first person's key.
			for _, cookie := range []string{cookie1416, own, "user_a:" + cookie1416, "@user_a:" + cookie1416} {
				page := c.page(t, b, cookie)
				require.NotContains(t, page, "my-private-question", "cookie %q", cookie)
				require.NotContains(t, page, "the notice of user_a", "cookie %q", cookie)
				require.JSONEq(t, `{"count":0}`, c.do(t, http.MethodGet, "/notices", nil, b, cookie), "cookie %q", cookie)
			}
			c.do(t, http.MethodPost, "/messages", url.Values{"prompt": {"hello"}}, b, cookie1416)
			raw, err := json.Marshal(c.model.captured[len(c.model.captured)-1].Messages)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "my-private-question", "the model went on with the other person's chat")

			require.Contains(t, c.page(t, a, cookie1416), "my-private-question")
		})
	}
}

func TestWebChat1416_AChatFromBeforeTheUpdate(t *testing.T) {
	wrote := time.Now().Add(-time.Hour)
	words := []chat.Message{{Role: "user", Content: "my-old-question"}, {Role: "assistant", Content: "yes"}}
	notice := chat.Message{Role: "assistant", Name: webchat.NoticeName, Content: "task done"}
	for _, tc := range []struct {
		name     string
		accounts int
		signedIn time.Time
		msgs     []chat.Message
		moves    bool
	}{
		{"written since this sign-in", 3, wrote.Add(-time.Hour), words, true},
		{"written before this sign-in", 3, wrote.Add(time.Minute), words, false},
		{"only a notice since this sign-in", 3, wrote.Add(-time.Hour), append(append([]chat.Message(nil), words...), notice), false},
		{"the only account", 1, wrote.Add(time.Minute), append(append([]chat.Message(nil), words...), notice), true},
		{"accounts not readable", 0, wrote.Add(time.Minute), words, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newChat1416(t, tc.accounts)
			// Only the operator view still gets an old chat (#1445).
			c.before(t, "operator", wrote, tc.msgs...)
			a := person1416{"user_a", auth.RoleAdmin, tc.signedIn}

			// Another view never takes it.
			require.NotContains(t, c.page(t, person1416{"user_a", auth.RoleUser, tc.signedIn}, cookie1416), "my-old-question")

			page := c.page(t, a, cookie1416)
			if !tc.moves {
				require.NotContains(t, page, "my-old-question")
				require.Contains(t, c.rows.rows, "operator:"+cookie1416, "a chat that is not theirs stays")
				return
			}
			require.Contains(t, page, "my-old-question")
			require.NotContains(t, c.rows.rows, "operator:"+cookie1416)

			require.NotContains(t, c.page(t, person1416{"user_b", auth.RoleAdmin, tc.signedIn}, cookie1416), "my-old-question")
		})
	}
}

// The double misses as the real repository does.
func TestSessionRows1416_KeepsTheMissContract(t *testing.T) {
	rows := &sessionRows1416{rows: map[string]*persistence.ChannelSession{}}
	repotest.AssertMiss(t, "ChannelSessionRepository.Load", func() (*persistence.ChannelSession, error) {
		return rows.Load(context.Background(), "webchat", "absent")
	})
}
