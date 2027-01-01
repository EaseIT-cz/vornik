//go:build e2e_http || e2e_ui

package testbed

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const telegramHost = "api.telegram.org"

// Telegram stands in for Telegram's server. The daemon's address of it is
// fixed, so the stand-in is a proxy that answers for that name with a
// certificate the daemon trusts, and refuses every other name (Refused).
type Telegram struct {
	// Env is what the daemon needs to reach it (Options.Env).
	Env []string

	mu       sync.Mutex
	names    map[int64][3]string
	sent     []TelegramMessage
	updates  []map[string]any
	nextID   int64
	refused  []string
	holdText string
	hold     chan struct{}
	held     chan struct{}
	changed  chan struct{}
	fault    func(w http.ResponseWriter, text string) bool
}

// TelegramMessage is one message that reached the stand-in.
type TelegramMessage struct {
	Chat int64
	Text string
}

// NewTelegram starts one for a test.
func NewTelegram(t testing.TB) *Telegram {
	t.Helper()
	tg := &Telegram{changed: make(chan struct{}), nextID: 100}
	cert, authority := certificate(t, telegramHost)
	api := httptest.NewUnstartedServer(http.HandlerFunc(tg.serve))
	api.TLS = &tls.Config{Certificates: []tls.Certificate{cert}} //nolint:gosec // a stand-in on loopback
	api.StartTLS()
	target := api.Listener.Addr().String()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != telegramHost+":443" {
			tg.mu.Lock()
			tg.refused = append(tg.refused, r.Method+" "+r.Host)
			tg.mu.Unlock()
			http.Error(w, "the testbed reaches no other host", http.StatusForbidden)
			return
		}
		there, err := net.Dial("tcp", target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		here, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = there.Close()
			return
		}
		go func() { _, _ = io.Copy(there, buffered); _ = there.Close() }()
		_, _ = io.Copy(here, there)
		_ = here.Close()
	}))
	t.Cleanup(func() {
		tg.Release()
		proxy.CloseClientConnections()
		api.CloseClientConnections()
		proxy.Close()
		api.Close()
	})
	ca := filepath.Join(t.TempDir(), "authority.pem")
	if err := os.WriteFile(ca, authority, 0o600); err != nil {
		t.Fatal(err)
	}
	tg.Env = []string{"HTTPS_PROXY=" + proxy.URL, "HTTP_PROXY=" + proxy.URL, "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost", "SSL_CERT_FILE=" + ca}
	return tg
}

func certificate(t testing.TB, host string) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "vornik testbed"}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		template.DNSNames, template.IPAddresses = nil, []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// Name gives a person the names Telegram sends with each message.
func (tg *Telegram) Name(person int64, first, last, username string) {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	if tg.names == nil {
		tg.names = map[int64][3]string{}
	}
	tg.names[person] = [3]string{first, last, username}
}

// Say is a message from the person with this Telegram id in a private chat.
func (tg *Telegram) Say(person int64, text string) {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	tg.nextID++
	who := map[string]any{"id": person, "is_bot": false, "first_name": "Example"}
	if n, ok := tg.names[person]; ok {
		who["first_name"], who["last_name"], who["username"] = n[0], n[1], n[2]
	}
	tg.updates = append(tg.updates, map[string]any{"update_id": tg.nextID, "message": map[string]any{"message_id": tg.nextID, "from": who,
		"chat": map[string]any{"id": person, "type": "private"}, "date": time.Now().Unix(), "text": text}})
	tg.wake()
}

// Tap is a press on the button with this data, by the person in a private chat.
func (tg *Telegram) Tap(person int64, data string) {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	tg.nextID++
	who := map[string]any{"id": person, "is_bot": false, "first_name": "Example"}
	tg.updates = append(tg.updates, map[string]any{"update_id": tg.nextID, "callback_query": map[string]any{"id": fmt.Sprint(tg.nextID), "from": who, "data": data,
		"message": map[string]any{"message_id": tg.nextID, "chat": map[string]any{"id": person, "type": "private"}, "date": time.Now().Unix()}}})
	tg.wake()
}

// Sent lists the messages that arrived and contain part, in order.
func (tg *Telegram) Sent(part string) (out []TelegramMessage) {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	for _, m := range tg.sent {
		if strings.Contains(m.Text, part) {
			out = append(out, m)
		}
	}
	return out
}

// Refused lists other addresses the daemon tried to reach.
func (tg *Telegram) Refused() []string {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	return append([]string(nil), tg.refused...)
}

// Hold makes the next message that contains part arrive without an answer.
// The channel closes when it has arrived: the moment to kill the daemon.
func (tg *Telegram) Hold(part string) <-chan struct{} {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	tg.holdText, tg.hold, tg.held = part, make(chan struct{}), make(chan struct{})
	return tg.held
}

// Release answers a held message.
func (tg *Telegram) Release() {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	if tg.hold != nil {
		close(tg.hold)
		tg.hold, tg.holdText = nil, ""
	}
}

// Disturb lets Telegram misbehave: fault sees each new or edited message first
// and says whether it has answered it itself; such a message is not in Sent. To
// break the connection it panics with http.ErrAbortHandler. nil ends it.
func (tg *Telegram) Disturb(fault func(w http.ResponseWriter, text string) bool) {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	tg.fault = fault
}

func (tg *Telegram) wake() { close(tg.changed); tg.changed = make(chan struct{}) }

func (tg *Telegram) serve(w http.ResponseWriter, r *http.Request) {
	ok := func(result any) { _ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result}) }
	switch r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:] {
	case "getUpdates":
		ok(tg.waitUpdates(r))
	case "sendMessage", "editMessageText":
		var m struct {
			Chat json.Number `json:"chat_id"`
			ID   int64       `json:"message_id"` // of the message an edit changes
			Text string      `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		chat, _ := m.Chat.Int64()
		tg.mu.Lock()
		fault := tg.fault
		tg.mu.Unlock()
		if fault != nil && fault(w, m.Text) {
			return
		}
		tg.mu.Lock()
		id := m.ID
		if id > 0 && id <= int64(len(tg.sent)) { // an edit is no second message
			tg.sent[id-1].Text = m.Text
		} else {
			tg.sent = append(tg.sent, TelegramMessage{chat, m.Text})
			id = int64(len(tg.sent))
		}
		var hold chan struct{}
		if tg.hold != nil && tg.held != nil && strings.Contains(m.Text, tg.holdText) {
			hold = tg.hold
			close(tg.held)
			tg.held = nil
		}
		tg.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		ok(map[string]any{"message_id": id, "chat": map[string]any{"id": chat}, "date": time.Now().Unix(), "text": m.Text})
	case "getMe":
		ok(map[string]any{"id": 1, "is_bot": true, "first_name": "Vornik", "username": "vornik_e2e_bot"})
	default:
		ok(true)
	}
}

// waitUpdates is the long poll: it answers when somebody has said something.
func (tg *Telegram) waitUpdates(r *http.Request) []map[string]any {
	offset, _ := json.Number(r.URL.Query().Get("offset")).Int64()
	limit := time.After(25 * time.Second)
	for {
		tg.mu.Lock()
		out := []map[string]any{}
		for _, u := range tg.updates {
			if u["update_id"].(int64) >= offset {
				out = append(out, u)
			}
		}
		changed := tg.changed
		tg.mu.Unlock()
		if len(out) > 0 {
			return out
		}
		select {
		case <-changed:
		case <-limit:
			return out
		case <-r.Context().Done():
			return out
		}
	}
}
