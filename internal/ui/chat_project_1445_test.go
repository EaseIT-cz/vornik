package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/retention"
	"vornik.io/vornik/internal/sessionstore"
	"vornik.io/vornik/internal/webchat"
)

// GitHub #1445, found at: production level (review of the code). A web chat was
// stored under the browser's cookie without its project, so after a restart the
// page of any project loaded it, and that project's model went on with it.

// person1445 is a signed-in person with the projects they may use now.
type person1445 struct {
	role     string
	projects []string
}

func (person1445) Name() string { return "session" }

func (p person1445) Authenticate(context.Context, auth.Credential) (*auth.Identity, error) {
	return &auth.Identity{Backend: "session", Subject: "user:user_a", Projects: p.projects, IssuedAt: time.Now(),
		Extra: map[string]any{auth.ExtraSessionRole: p.role, auth.ExtraSessionUserID: "user_a", auth.ExtraSessionID: "s"}}, nil
}

// site1445 is a console with projects p1 and p2 that can restart: the stored rows
// stay, the memory goes. Without rows it stores nothing, as on SQLite.
type site1445 struct {
	*Server
	t      *testing.T
	root   string
	rows   *sessionRows1416
	model  *stubChatDispatcher
	signIn bool
}

func newSite1445(t *testing.T, stored bool) *site1445 {
	root := writeSwarmFixture(t)
	p1, err := os.ReadFile(filepath.Join(root, "projects", "p1.yaml"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects", "p2.yaml"), []byte(strings.ReplaceAll(string(p1), "p1", "p2")), 0o600))
	c := &site1445{t: t, root: root, model: &stubChatDispatcher{reply: "the answer"}, signIn: true}
	if stored {
		c.rows = &sessionRows1416{rows: map[string]*persistence.ChannelSession{}}
	}
	c.restart()
	return c
}

func (c *site1445) restart() {
	c.Server, _ = swarmEditServer(c.t, c.root)
	c.chatDispatcher = c.model
	c.identityRepo = people1416{n: 3}
	if c.rows != nil {
		c.chatSessionPersister = sessionstore.New(c.rows, "webchat", zerolog.Nop())
	}
}

func (c *site1445) do(method, path string, form url.Values, p person1445, cookie string) (int, string) {
	c.t.Helper()
	r := httptest.NewRequest(method, "/ui/projects/"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: "vornik_session", Value: "session"})
	r.Header.Set(authsession.CSRFHeaderName, authsession.CSRFToken("session"))
	r.AddCookie(&http.Cookie{Name: chatSessionCookie, Value: cookie})
	rec := httptest.NewRecorder()
	cfg := api.AuthConfig{}
	if c.signIn {
		cfg = api.AuthConfig{Enabled: true, SessionBackend: p}
	}
	api.AuthMiddleware(cfg)(http.StripPrefix("/ui", c.Handler())).ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

// sees reports whether text is on the project's chat page or among its notices.
func (c *site1445) sees(project, text string, p person1445, cookie string) bool {
	c.t.Helper()
	code, page := c.do(http.MethodGet, project+"/chat", nil, p, cookie)
	require.Equal(c.t, http.StatusOK, code, page)
	_, notices := c.do(http.MethodGet, project+"/chat/notices", nil, p, cookie)
	return strings.Contains(page, text) || strings.Contains(notices, text)
}

// asks sends a message and reports whether the model got the chat of p1 with it.
func (c *site1445) asks(project string, p person1445) bool {
	c.t.Helper()
	code, body := c.do(http.MethodPost, project+"/chat/messages", url.Values{"prompt": {"hello-" + project}}, p, cookie1416)
	require.Equal(c.t, http.StatusOK, code, body)
	raw, err := json.Marshal(c.model.captured[len(c.model.captured)-1].Messages)
	require.NoError(c.t, err)
	return strings.Contains(string(raw), "secret-of-p1")
}

func TestWebChat1445_AChatStaysInItsProject(t *testing.T) {
	both := []string{"p1", "p2"}
	for _, role := range []string{auth.RoleUser, auth.RoleAdmin} {
		for _, stored := range []bool{true, false} {
			t.Run(role+map[bool]string{true: ", stored", false: ", in memory only (SQLite)"}[stored], func(t *testing.T) {
				c := newSite1445(t, stored)
				p := person1445{role, both}
				_, _ = c.do(http.MethodPost, "p1/chat/messages", url.Values{"prompt": {"secret-of-p1"}}, p, cookie1416)
				own := webchat.HistoryKey(role == auth.RoleAdmin, "user_a", "p1", cookie1416)
				require.NoError(t, c.DeliverWebChatNotice(context.Background(), own, "notice secret-of-p1"))
				require.True(t, c.sees("p1", "secret-of-p1", p, cookie1416))
				if stored {
					c.restart()
				}

				p.projects = []string{"p2"} // the person loses p1
				for _, cookie := range []string{cookie1416, own, "p1:" + cookie1416, "#p1:" + cookie1416} {
					require.False(t, c.sees("p2", "secret-of-p1", p, cookie), "cookie %q", cookie)
				}
				require.False(t, c.asks("p2", p), "the model of p2 went on with p1's chat")
				if stored {
					c.restart()
				}

				p.projects = both
				require.True(t, c.sees("p1", "secret-of-p1", p, cookie1416), "p1's chat goes on")
				require.False(t, c.sees("p1", "hello-p2", p, cookie1416))
				require.True(t, c.asks("p1", p))

				c.ForgetProjectChats("p1")
				if !stored {
					require.False(t, c.sees("p1", "secret-of-p1", p, cookie1416), "p1 was deleted and made again")
				}
				require.True(t, c.sees("p2", "hello-p2", p, cookie1416))
			})
		}
	}
}

// A chat from before the update can hold text of several projects: only who may
// see every project gets it, on the page of the project its row records.
func TestWebChat1445_AMixedOldChat(t *testing.T) {
	const old = "secret-of-p1"
	words, err := json.Marshal([]chat.Message{{Role: "user", Content: old}, {Role: "assistant", Content: "yes"}, {Role: "user", Content: "of p2"}})
	require.NoError(t, err)
	for _, tc := range []struct {
		name, key, role string
		signIn, gets    bool
	}{
		{"a member", "member@user_a:", auth.RoleUser, true, false},
		{"a member, a key without a person", "member:", auth.RoleUser, true, false},
		{"an administrator", "operator@user_a:", auth.RoleAdmin, true, true},
		{"an administrator, a key without a person that cannot be theirs", "operator:", auth.RoleAdmin, true, false},
		{"without sign-in", "operator:", auth.RoleUser, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSite1445(t, true)
			c.signIn = tc.signIn
			id := tc.key + cookie1416
			c.rows.next++
			c.rows.rows[id] = &persistence.ChannelSession{Kind: "webchat", SessionID: id, ActiveProject: "p2", History: words, UpdatedAt: time.Now().Add(-time.Hour), Version: c.rows.next}
			before := *c.rows.rows[id]
			p := person1445{tc.role, []string{"p1", "p2"}}

			require.False(t, c.sees("p1", old, p, cookie1416), "the row records p2")
			if tc.gets {
				require.NoError(t, c.DeliverWebChatNotice(context.Background(), id, "a late notice"), "a task of the old chat ends before the page is opened")
				require.True(t, c.sees("p2", old, p, cookie1416))
				require.True(t, c.sees("p2", "a late notice", p, cookie1416))
				require.True(t, c.asks("p2", p))
				require.NotContains(t, c.rows.rows, id, "it moved")
				return
			}
			require.False(t, c.sees("p2", old, p, cookie1416))
			require.False(t, c.asks("p2", p))
			if tc.role == auth.RoleUser {
				require.ErrorIs(t, c.DeliverWebChatNotice(context.Background(), id, "a late notice"), webchat.ErrUnknownSession)
			}
			require.Equal(t, before, *c.rows.rows[id], "the old chat stays as it was, for the person's export and erasure")
		})
	}
}

// The sweeper deletes a stored chat when no browser can still hold its cookie.
func TestCookieLivesAsLongAsTheChat(t *testing.T) {
	s, _ := chatTestServer(t, "")
	rec := httptest.NewRecorder()
	s.ChatPage(rec, httptest.NewRequest(http.MethodGet, "/projects/p1/chat", nil), "p1")
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == chatSessionCookie {
			require.Equal(t, retention.WebChatDays*24*3600, ck.MaxAge)
			return
		}
	}
	t.Fatal("no chat cookie")
}
