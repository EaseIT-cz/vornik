package authsession

import (
	"context"
	"net/http"

	"github.com/rs/zerolog"
)

// Logout is POST /ui/logout for every edition: it ends the session that
// authenticated the request, clears the cookies a sign-in set and the web
// chat's, so the next person starts a chat of their own (#1416), and shows the
// sign-in page.
type Logout struct {
	Logger zerolog.Logger
	// SessionID names the session that authenticated the request, "" for none.
	SessionID func(context.Context) string
	Revoke    func(ctx context.Context, sessionID string) error
	// Secure says whether the cookies were set for HTTPS only.
	Secure func(*http.Request) bool
}

func (l Logout) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if l.SessionID != nil {
		if id := l.SessionID(r.Context()); id != "" {
			// Every revoke error is swallowed, an already-dead session's too:
			// the cookies are cleared either way.
			if err := l.Revoke(r.Context(), id); err != nil {
				l.Logger.Warn().Err(err).Msg("sign out: session revoke failed")
			}
		}
	}
	for _, name := range []string{SessionCookieName, CSRFCookieName, UIMarkerCookieName, CapsCookieName, ChatCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name: name, Path: "/", MaxAge: -1, // the path it was set with
			HttpOnly: name == SessionCookieName || name == ChatCookieName, Secure: l.Secure(r), SameSite: http.SameSiteLaxMode,
		})
	}
	http.Redirect(w, r, "/ui/login", http.StatusFound)
}
