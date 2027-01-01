package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
)

// TestCreateFromText_1402_DestinationOfAScopedCaller: a reminder is a message
// the daemon sends. A key or a session limited to one project could name any
// person and any chat (GitHub #1402, found by the journey TestTwoPeople). It
// may now name only a chat linked to its own account, or one that Vornik
// recorded in the project by itself.
func TestCreateFromText_1402_DestinationOfAScopedCaller(t *testing.T) {
	key := func(r *http.Request) *http.Request {
		ctx := context.WithValue(r.Context(), authEnabledKey, true)
		return r.WithContext(context.WithValue(ctx, projectIDKey, []string{"p"}))
	}
	session := func(role string, projects ...string) func(*http.Request) *http.Request {
		return func(r *http.Request) *http.Request {
			ctx := context.WithValue(r.Context(), authEnabledKey, true)
			if projects != nil {
				ctx = context.WithValue(ctx, projectIDKey, projects)
			}
			return r.WithContext(context.WithValue(ctx, identityKey, &auth.Identity{Subject: "me",
				Extra: map[string]any{auth.ExtraSessionUserID: "me", auth.ExtraSessionRole: role}}))
		}
	}
	unlimited := func(r *http.Request) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), authEnabledKey, true))
	}
	turn := func(chat, user, project string) []*persistence.ChatAuditEntry {
		return []*persistence.ChatAuditEntry{{ID: "1", ChatID: chat, UserID: user, ProjectID: project}}
	}
	reminder := func(via, project, operator, ref string) map[string]*persistence.Reminder {
		return map[string]*persistence.Reminder{"r": {ID: "r", CreatedVia: via, ProjectID: project, OperatorID: operator, Channel: "telegram", ChannelRef: ref}}
	}
	const together, required = "not known together", "project_id is required"

	for _, tc := range []struct {
		name                     string
		as                       func(*http.Request) *http.Request
		project, operator, where string // where is channel:channel_ref
		turns                    []*persistence.ChatAuditEntry
		rows                     map[string]*persistence.Reminder
		refusal                  string // "" = created
	}{
		{name: "key, unknown chat", as: key, project: "p", operator: "telegram:42", where: "telegram:42", refusal: together},
		{name: "session, unknown chat", as: session("user", "p"), project: "p", operator: "telegram:42", where: "telegram:42", refusal: together},
		{name: "key, no project", as: key, operator: "telegram:42", where: "telegram:42", turns: turn("42", "telegram:42", "p"), refusal: required},
		{name: "session, own linked chat but no project", as: session("user", "p"), operator: "telegram:7", where: "telegram:7", refusal: required},
		{name: "session, own linked chat", as: session("user", "p"), project: "p", operator: "telegram:7", where: "telegram:7"},
		{name: "session, own name with another chat", as: session("user", "p"), project: "p", operator: "telegram:7", where: "telegram:42", refusal: together},
		{name: "session, another name with the own chat", as: session("user", "p"), project: "p", operator: "telegram:42", where: "telegram:7", refusal: together},
		{name: "session, somebody else's linked chat", as: session("user", "p"), project: "p", operator: "telegram:8", where: "telegram:8", refusal: together},
		{name: "key, a Telegram turn in the project", as: key, project: "p", operator: "telegram:42", where: "telegram:42", turns: turn("42", "telegram:42", "p")},
		{name: "key, a Slack turn in the project", as: key, project: "p", operator: "slack:U1", where: "slack:C1", turns: turn("slack:C1", "slack:U1", "p")},
		{name: "key, the turn was in another project", as: key, project: "p", operator: "telegram:42", where: "telegram:42", turns: turn("42", "telegram:42", "q"), refusal: together},
		{name: "key, the turn was another person's", as: key, project: "p", operator: "telegram:42", where: "telegram:-100", turns: turn("-100", "telegram:9", "p"), refusal: together},
		{name: "key, a turn without a speaker", as: key, project: "p", operator: "telegram:42", where: "telegram:42", turns: turn("42", "", "p"), refusal: together},
		{name: "key, a bare chat id is Telegram's only", as: key, project: "p", operator: "slack:U1", where: "slack:C1", turns: turn("C1", "slack:U1", "p"), refusal: together},
		{name: "key, a reminder set in chat", as: key, project: "p", operator: "telegram:42", where: "telegram:42", rows: reminder("chat", "p", "telegram:42", "42")},
		{name: "key, a reminder made here opens nothing", as: key, project: "p", operator: "telegram:42", where: "telegram:42", rows: reminder("api_nl", "p", "telegram:42", "42"), refusal: together},
		{name: "key, a chat reminder of another project", as: key, project: "p", operator: "telegram:42", where: "telegram:42", rows: reminder("chat", "q", "telegram:42", "42"), refusal: together},
		{name: "unlimited key", as: unlimited, operator: "telegram:42", where: "telegram:42"},
		{name: "administrator", as: session("admin"), operator: "telegram:42", where: "telegram:42"},
		{name: "administrator with projects", as: session("admin", "p"), operator: "telegram:42", where: "telegram:42"},
	} {
		for _, dry := range []string{"false", "true"} {
			t.Run(tc.name+", dry run "+dry, func(t *testing.T) {
				accounts := newAccountsStubRepo()
				accounts.users["me"] = &persistence.User{ID: "me"}
				accounts.users["other"] = &persistence.User{ID: "other"}
				accounts.bindings["telegram:7"] = "me"
				accounts.bindings["telegram:8"] = "other"
				repo, model := &reminderRepoSpy{rows: tc.rows}, &chatStub{body: validParserBody}
				s := NewServer(WithLogger(zerolog.Nop()), WithReminderRepository(repo), WithChatProvider(model),
					WithAccountsService(authz.NewAccounts(accounts, &accountsStubAudit{})),
					WithChatAuditRepository(&stubChatAuditAdminRepo{rows: tc.turns}))
				channel, ref, _ := strings.Cut(tc.where, ":")
				body := `{"text":"in 3 hours check the deploy","dry_run":` + dry + `,"project_id":"` + tc.project + `","operator_id":"` + tc.operator +
					`","channel":"` + channel + `","channel_ref":"` + ref + `"}`
				rec := httptest.NewRecorder()
				s.CreateReminderFromText(rec, tc.as(httptest.NewRequest(http.MethodPost, "/api/v1/reminders/from-text", strings.NewReader(body))))

				if tc.refusal == "" {
					if rec.Code/100 != 2 {
						t.Fatalf("status=%d, want it allowed; body=%s", rec.Code, rec.Body.String())
					}
					return
				}
				if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), tc.refusal) {
					t.Errorf("status=%d body=%s, want 403 with %q", rec.Code, rec.Body.String(), tc.refusal)
				}
				if len(repo.inserted) != 0 || model.calls.Load() != 0 {
					t.Errorf("a refused request stored %d reminders and called the model %d times", len(repo.inserted), model.calls.Load())
				}
			})
		}
	}
}

// TestCreateFromText_1402_UnreadableRecordRefuses: when the chats cannot be
// read, nothing is created.
func TestCreateFromText_1402_UnreadableRecordRefuses(t *testing.T) {
	repo := &reminderRepoSpy{}
	s := NewServer(WithLogger(zerolog.Nop()), WithReminderRepository(repo), WithChatProvider(&chatStub{body: validParserBody}),
		WithChatAuditRepository(&stubChatAuditAdminRepo{listErr: errors.New("database is away")}))
	body := strings.Replace(validRequestBody(), `"text"`, `"project_id":"p","text"`, 1)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/reminders/from-text", strings.NewReader(body))
	ctx := context.WithValue(req.Context(), authEnabledKey, true)
	rec := httptest.NewRecorder()
	s.CreateReminderFromText(rec, req.WithContext(context.WithValue(ctx, projectIDKey, []string{"p"})))
	if rec.Code != http.StatusInternalServerError || len(repo.inserted) != 0 || strings.Contains(rec.Body.String(), "database is away") {
		t.Errorf("status=%d body=%s stored=%d", rec.Code, rec.Body.String(), len(repo.inserted))
	}
}
