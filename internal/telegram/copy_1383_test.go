package telegram

// GitHub #1383: a password sent in a chat could not be copied on its own. Only
// some messages were rendered; the assistant's answers, whole or streamed, and
// forum messages went out with visible backticks. Found at: production (the
// operator). These tests read the requests that reach a stand-in Telegram.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"vornik.io/vornik/internal/aimark"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
)

const hardValue1383 = "p<b>&amp;_*[x](y)~\\ž🔑9"

type tgRequest1383 struct {
	Method    string
	Text      string          `json:"text"`
	ParseMode string          `json:"parse_mode"`
	Thread    int64           `json:"message_thread_id"`
	Entities  []messageEntity `json:"entities"`
}

func (r tgRequest1383) code() []string { return codeIn(r.Text, r.Entities) }

// fakeTelegram1383 answers like the Bot API. With refuse, it refuses every
// message that carries formatting.
type fakeTelegram1383 struct {
	got    []tgRequest1383
	photo  map[string]string
	refuse string
}

func (f *fakeTelegram1383) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if method == "sendPhoto" {
		_ = r.ParseMultipartForm(1 << 20)
		f.photo = map[string]string{}
		for k, v := range r.MultipartForm.Value {
			f.photo[k] = v[0]
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7}}`))
		return
	}
	body, _ := io.ReadAll(r.Body)
	req := tgRequest1383{Method: method}
	_ = json.Unmarshal(body, &req)
	f.got = append(f.got, req)
	if f.refuse != "" && len(req.Entities) > 0 {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"` + f.refuse + `"}`))
		return
	}
	_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7}}`))
}

func newFake1383(t *testing.T) (*Bot, *fakeTelegram1383, *tgMarkLedger) {
	t.Helper()
	f := &fakeTelegram1383{}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	bot := newTestBotWithStub(t, server)
	bot.forumChatID = -1001
	det, err := secrets.NewMultiDetector(secrets.Config{})
	if err != nil {
		t.Fatal(err)
	}
	bot.SetSecretsDetector(det)
	ledger := &tgMarkLedger{}
	bot.SetAIMarker(aimark.NewMarker(aimark.NewSigner(make([]byte, 32)), ledger, func() string { return "t" }, nil, nil))
	return bot, f, ledger
}

// Every way an assistant's words reach Telegram.
var paths1383 = map[string]func(*Bot, string) error{
	"answer sent whole": func(b *Bot, text string) error {
		_, err := NewChannel(b).Send(context.Background(), conversation.ChannelMessage{SessionID: "555", Text: text})
		return err
	},
	"answer streamed": func(b *Bot, text string) error {
		s, err := NewChannel(b).StreamingSend(context.Background(), "555")
		if err != nil {
			return err
		}
		s.(*telegramStream).minEditEvery = 0 // every piece is an edit
		half := len(text) / 2
		for !strings.HasPrefix(text[half:], " ") {
			half--
		}
		for _, piece := range []string{text[:half], text[half:]} {
			if err := s.Append(piece); err != nil {
				return err
			}
		}
		_, err = s.Close()
		return err
	},
	"forum topic": func(b *Bot, text string) error {
		_, err := b.sendForumMessage(context.Background(), 77, text)
		return err
	},
	"question with buttons": func(b *Bot, text string) error {
		_, err := NewChannel(b).Send(context.Background(), conversation.ChannelMessage{SessionID: "555", Text: text,
			Buttons: [][]conversation.MessageButton{{{Label: "Yes", CallbackData: "y"}}}})
		return err
	},
	"bot message": func(b *Bot, text string) error { return b.sendMessage(context.Background(), 555, text) },
}

func TestTelegram1383_TheValueAloneIsCode(t *testing.T) {
	for name, send := range paths1383 {
		t.Run(name, func(t *testing.T) {
			bot, f, ledger := newFake1383(t)
			if err := send(bot, "Here is the page, open it with `"+hardValue1383+"` today."); err != nil {
				t.Fatal(err)
			}
			last := f.got[len(f.got)-1]
			if want := "Here is the page, open it with " + hardValue1383 + " today."; last.Text != want {
				t.Errorf("text %q, want %q", last.Text, want)
			}
			if !reflect.DeepEqual(last.code(), []string{hardValue1383}) || last.ParseMode != "" {
				t.Errorf("copied %q (parse mode %q), want the value", last.code(), last.ParseMode)
			}
			if !ledger.has(last.Text) {
				t.Error("Art 50: no ledger row for the text the person received")
			}
			if name == "forum topic" && last.Thread != 77 {
				t.Errorf("thread %d, want 77", last.Thread)
			}
		})
	}
}

// The assistant got a password from a tool and names it without backticks, or
// is asked for it again later. The production case was a published page. The value is still one tap, the link is still a
// link, and not one character of the answer changes.
func TestTelegram1383_APublishedPagesPasswordIsCodeWithoutBackticks(t *testing.T) {
	const password, link = "vK7-qp2Xw_9Lm", "https://pages.test/p/k3J9-xQ"
	for _, path := range []string{"answer sent whole", "answer streamed"} {
		for _, text := range []string{
			"The page is ready: " + link + "\nPassword: " + password + "\nShare it separately.",
			"- Link: " + link + "\n- **Viewing password:** " + password,
			"- **Password**: **" + password + "**",
			"The page is ready.\n**Password: " + password + "**",
			"| Link | " + link + " |\n|---|---|\n| Password | " + password + " |",
			"The viewing password: " + password + ". It opens " + link,
		} {
			bot, f, ledger := newFake1383(t)
			if err := paths1383[path](bot, text); err != nil {
				t.Fatal(err)
			}
			last := f.got[len(f.got)-1]
			if last.Text != text || !ledger.has(text) {
				t.Errorf("%s: the text changed: %q", path, last.Text)
			}
			if !reflect.DeepEqual(last.code(), []string{password}) {
				t.Errorf("%s: %q marks %q", path, text, last.code())
			}
		}
	}
}

func TestTelegram1383_RefusedFormattingIsSentAgainPlain(t *testing.T) {
	for _, refusal := range []string{"Bad Request: can't parse entities: unsupported start tag", "Bad Request: ENTITY_BOUNDS_INVALID"} {
		for name, send := range paths1383 {
			t.Run(name, func(t *testing.T) {
				bot, f, ledger := newFake1383(t)
				f.refuse = refusal
				if err := send(bot, "open it with `s3-X9` today."); err != nil {
					t.Fatal(err)
				}
				n := len(f.got)
				last := f.got[n-1]
				if n < 2 || len(f.got[n-2].Entities) == 0 || last.Method != f.got[n-2].Method {
					t.Fatalf("no second try: %+v", f.got)
				}
				if last.Text != "open it with s3-X9 today." || len(last.Entities) != 0 || !ledger.has(last.Text) {
					t.Errorf("last request %+v", last)
				}
			})
		}
	}
}

// Another refusal is not repeated, and is still an error.
func TestTelegram1383_OtherRefusalIsNotRepeated(t *testing.T) {
	bot, f, _ := newFake1383(t)
	f.refuse = "Bad Request: chat not found"
	if err := paths1383["answer sent whole"](bot, "open it with `s3-X9` today."); err == nil {
		t.Error("the refusal was swallowed")
	}
	if len(f.got) != 1 {
		t.Errorf("%d requests, want 1", len(f.got))
	}
}

// The credentials of a finished task: a backtick in the value, and a secrets
// check that keeps this value and removes another.
func TestTelegram1383_TaskCredentialIsExact(t *testing.T) {
	for _, value := range []string{hardValue1383, "a`b", "`a`", "two\nlines"} {
		bot, f, _ := newFake1383(t)
		bot.taskCredentialRepo = &fakeTaskCredRepo{creds: []*persistence.TaskCredential{{TaskID: "t1", Label: "password", Value: value}}}
		section, allow := bot.renderCredentialsSection(context.Background(), &persistence.Task{ID: "t1"}, 42)
		if _, err := bot.sendMessageGetIDAllow(context.Background(), 42, "Token: ghp_abcdefghijklmnopqrstuvwxyz0123456789"+section, allow); err != nil {
			t.Fatal(err)
		}
		if got := f.got[0]; !reflect.DeepEqual(got.code(), []string{value}) || strings.Contains(got.Text, "ghp_") {
			t.Errorf("value %q: copied %q from %q", value, got.code(), got.Text)
		}
	}
}

func TestTelegram1383_FixedTexts(t *testing.T) {
	bot, f, _ := newFake1383(t)
	if err := bot.handleLinkIssue(context.Background(), 42, "telegram:42"); err != nil {
		t.Fatal(err)
	}
	code := f.got[0].code()
	if len(code) != 2 || code[1] != "/link "+code[0] || !strings.HasPrefix(f.got[0].Text, "Link code: "+code[0]+"\n") {
		t.Errorf("link code message %q marks %q", f.got[0].Text, code)
	}

	const command = "vornikctl scraper login start -p a --url https://x.example/?a=1&b=2"
	if err := bot.sendPhotoBytes(context.Background(), 42, []byte("jpeg"), buildBlockCaption("a", "x.example", "captcha", "", command)); err != nil {
		t.Fatal(err)
	}
	var entities []messageEntity
	if err := json.Unmarshal([]byte(f.photo["caption_entities"]), &entities); err != nil {
		t.Fatalf("caption entities %q: %v", f.photo["caption_entities"], err)
	}
	if got := codeIn(f.photo["caption"], entities); !reflect.DeepEqual(got, []string{command}) {
		t.Errorf("photo caption marks %q", got)
	}
}
