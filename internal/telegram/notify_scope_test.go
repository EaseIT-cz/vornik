package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Three alerts went to every entry of telegram.allowed_users, also to a person
// scoped to another project and to one written down as refused. A web write's
// alert carries a picture of the filled form. Found at: review, 2026-12-26.
func TestProjectAlertsGoOnlyToWhoReachesTheProject(t *testing.T) {
	var to []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sendPhoto") {
			_ = r.ParseMultipartForm(1 << 20)
			to = append(to, r.FormValue("chat_id"))
		} else {
			var body struct {
				ChatID int64 `json:"chat_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			to = append(to, strconv.FormatInt(body.ChatID, 10))
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer srv.Close()
	b := stubBot(srv.URL)
	b.config.AllowedUsers = map[int64]UserAccess{
		1: {Allowed: true, Projects: []string{"*"}},
		2: {Allowed: true, Projects: []string{"garden"}},
		3: {Allowed: true, Projects: []string{"claims"}},
		4: {Allowed: false, Projects: []string{"*"}},
		5: {Allowed: true},
	}
	ctx, photo := context.Background(), []byte{0xff, 0xd8}
	for name, send := range map[string]func() error{
		"web write": func() error {
			return b.NotifyWebWritePending(ctx, "claims", "claims.example", "w1", "https://v/inbox", photo)
		},
		"broker write": func() error { return b.NotifyBrokerActionsPending(ctx, "claims", "t1", 1, "https://v/inbox") },
		"blocked scraper": func() error {
			return b.NotifyScraperBlock(ctx, "claims", "claims.example", "captcha", "", "login", photo)
		},
	} {
		t.Run(name, func(t *testing.T) {
			to = nil
			if err := send(); err != nil {
				t.Fatal(err)
			}
			slices.Sort(to)
			if !slices.Equal(to, []string{"1", "3"}) {
				t.Errorf("sent to %v, want the two people who reach the project", to)
			}
		})
	}
}
