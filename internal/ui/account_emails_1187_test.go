package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1187: both accounts pages show the address beside the name with its
// verified state, an unverified address is never shown as verified, and
// markup in either is escaped.
func TestAccountPages1187_NameAndAddressSideBySide(t *testing.T) {
	row := func(name, email string, verified bool) []persistence.UserAdminView {
		return []persistence.UserAdminView{{UserID: "user_1", DisplayName: name, Identities: []persistence.UserIdentityRef{
			{Channel: "vornikcloud", ExternalID: "sub-1", Display: name, Email: email, EmailVerified: verified}}}}
	}
	cases := []struct {
		name  string
		users []persistence.UserAdminView
		want  string // the text right after the name's own line, tags dropped
	}{
		{"verified", row("Ada", "ada@acme.example", true), "Ada ada@acme.example verified by vornikcloud user_1"},
		{"unverified", row("Ada", "ada@acme.example", false), "Ada ada@acme.example not verified by vornikcloud user_1"},
		{"none", row("Ada", "", false), "Ada no email on record user_1"},
		{"markup", row(`<b>x</b>`, `<script>@evil.example`, false), "&lt;b&gt;x&lt;/b&gt; &lt;script&gt;@evil.example not verified by vornikcloud user_1"},
	}
	pages := map[string]func(*stubUsersIdentityRepo) string{
		"admin_users": func(repo *stubUsersIdentityRepo) string {
			rec := httptest.NewRecorder()
			usersServer(repo, &stubAdminAuditRepo{}).AdminUsers(rec, httptest.NewRequest(http.MethodGet, "/admin/users", nil))
			return rec.Body.String()
		},
		"operator_accounts": func(repo *stubUsersIdentityRepo) string {
			s, r := operatorKeysServer()
			r.users = repo.users
			rec := httptest.NewRecorder()
			s.operatorAccountsRouter(rec, withAuthOff(httptest.NewRequest(http.MethodGet, "/operator/accounts", nil)))
			return rec.Body.String()
		},
	}
	for page, render := range pages {
		for _, c := range cases {
			t.Run(page+"/"+c.name, func(t *testing.T) {
				body := render(&stubUsersIdentityRepo{users: c.users})
				if got := textOnly1187(body); !strings.Contains(got, c.want) {
					i := strings.Index(got, "user_1")
					t.Errorf("want %q; the text before the id is %q", c.want, got[max(0, i-200):max(0, i)])
				}
			})
		}
	}
}

// textOnly1187 drops tags and folds white space.
func textOnly1187(html string) string {
	var b strings.Builder
	in := false
	for _, r := range html {
		switch {
		case r == '<':
			in = true
			b.WriteByte(' ')
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
