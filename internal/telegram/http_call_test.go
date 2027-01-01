package telegram

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/voice"
)

const exampleToken = "1:an-example-token"

// anyThreadRepo switches forum topics on; no call here uses it.
type anyThreadRepo struct {
	persistence.TelegramThreadRepository
}

type brokenLine struct{ cause error }

func (l brokenLine) RoundTrip(*http.Request) (*http.Response, error) { return nil, l.cause }

// GitHub #1404, found 2026-12-25 while fixing #1394: Go puts the address into
// the error of a failed call, and Telegram's address holds the bot's token. The
// error went to the log, to a reminder's last_error and, when send_artifact
// failed, to the model.
func TestNoCallsErrorHoldsTheToken(t *testing.T) {
	calls := map[string]func(context.Context, *Bot) error{
		"answerCallbackQuery": func(ctx context.Context, b *Bot) error { return b.answerCallbackQuery(ctx, "q", "text", false) },
		"closeForumTopic":     func(ctx context.Context, b *Bot) error { return b.closeForumTopic(ctx, 7) },
		"createForumTopic":    func(ctx context.Context, b *Bot) error { _, err := b.createForumTopic(ctx, "topic"); return err },
		"downloadFile": func(ctx context.Context, b *Bot) error {
			return b.downloadFile(ctx, "photos/1.jpg", filepath.Join(t.TempDir(), "f"))
		},
		"editMessageText": func(ctx context.Context, b *Bot) error { return b.editMessageText(ctx, 100, 7, "text") },
		"fetchTelegramBytes": func(ctx context.Context, b *Bot) error {
			_, err := b.fetchTelegramBytes(ctx, "voice/1.ogg")
			return err
		},
		"getFile":    func(ctx context.Context, b *Bot) error { _, err := b.getFile(ctx, "f"); return err },
		"getUpdates": func(ctx context.Context, b *Bot) error { _, err := b.getUpdates(ctx, 0); return err },
		"ProbeToken": func(ctx context.Context, b *Bot) error {
			_, err := ProbeToken(ctx, b.httpClient, b.config.Token)
			return err
		},
		"sendArtifactFile": func(ctx context.Context, b *Bot) error {
			return b.sendDocumentFromReader(ctx, 100, strings.NewReader("x"), "a.txt", "")
		},
		"sendDocumentToForumOnce": func(ctx context.Context, b *Bot) error {
			_, err := b.sendDocumentToForumOnce(ctx, 7, []byte("x"), "a.txt", "")
			return err
		},
		"sendVoice": func(ctx context.Context, b *Bot) error {
			_, err := b.sendVoice(ctx, 100, voice.Audio{Bytes: []byte("x")})
			return err
		},
		"sendMessage":    func(ctx context.Context, b *Bot) error { _, err := b.sendMessageGetID(ctx, 100, "text"); return err },
		"sendPhotoBytes": func(ctx context.Context, b *Bot) error { return b.sendPhotoBytes(ctx, 100, []byte("x"), "") },
	}
	for name, call := range calls {
		for why, c := range map[string]struct {
			token string
			cause error
		}{
			"the connection breaks":      {exampleToken, errors.New("connection reset")},
			"the address does not parse": {exampleToken + "\n", nil}, // a token pasted with its line break
		} {
			t.Run(name+"/"+why, func(t *testing.T) {
				server := httptest.NewServer(http.NotFoundHandler())
				defer server.Close()
				b := newTestBotWithStub(t, server)
				var log bytes.Buffer
				b.logger = zerolog.New(&log)
				b.forumChatID, b.threadRepo = -1001, anyThreadRepo{}
				b.config.Token = c.token
				b.baseURL = "https://api.telegram.org/bot" + c.token
				b.httpClient = &http.Client{Transport: brokenLine{c.cause}}

				err := call(context.Background(), b)
				if err == nil {
					t.Fatal("no error")
				}
				if strings.Contains(err.Error(), "an-example-token") {
					t.Errorf("the error holds the token: %v", err)
				}
				if c.cause != nil && !strings.Contains(err.Error(), "connection reset") {
					t.Errorf("the error does not say why: %v", err)
				}
				if strings.Contains(log.String(), "an-example-token") {
					t.Errorf("the log holds the token: %s", log.String())
				}
			})
		}
	}
}

// The bot's menu is set at start, and a failure is only logged.
func TestRegisterBotMenu_1404_TheLogHasNoToken(t *testing.T) {
	for _, token := range []string{exampleToken, exampleToken + "\n"} {
		var log bytes.Buffer
		b := &Bot{logger: zerolog.New(&log), baseURL: "https://api.telegram.org/bot" + token,
			httpClient: &http.Client{Transport: brokenLine{errors.New("connection reset")}}}
		b.registerBotMenu(context.Background())
		if log.Len() == 0 || strings.Contains(log.String(), "an-example-token") {
			t.Errorf("log %q, want the failure without the token", log.String())
		}
	}
}

// A caller still sees that its own time ran out.
func TestDoRequest_KeepsTheCause(t *testing.T) {
	req, err := newRequest(context.Background(), http.MethodGet, "https://api.telegram.org/bot"+exampleToken+"/getMe", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := doRequest(&http.Client{Transport: brokenLine{context.DeadlineExceeded}}, req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error %v, want the deadline", err)
	}
}

// Every request of this package is made in http_call.go, so a new call cannot
// bring the token back.
func TestEveryRequestIsMadeInOnePlace(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	examined := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "http_call.go" {
			continue
		}
		examined++
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, direct := range []string{"http.NewRequest", ".Do(", "http.Get(", "http.Post", "httpClient.Get(", "httpClient.Post", "http.DefaultClient."} {
			if bytes.Contains(src, []byte(direct)) {
				t.Errorf("%s uses %s; use newRequest and doRequest", f, direct)
			}
		}
	}
	if examined < 10 {
		t.Errorf("examined %d files, want the package", examined)
	}
}
