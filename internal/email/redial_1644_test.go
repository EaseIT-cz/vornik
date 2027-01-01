package email

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// deadMailServer accepts connections and drops them, as a mail server that is
// starting does. It counts them.
func deadMailServer(t *testing.T) (port int, dials *atomic.Int32) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	dials = &atomic.Int32{}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			_ = conn.Close()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port, dials
}

func channel1644(t *testing.T, port int, client IMAPClient) *Channel {
	t.Helper()
	cfg := validConfig()
	cfg.IMAPHost, cfg.IMAPPort, cfg.IMAPClient = "127.0.0.1", port, client
	cfg.PollInterval = 10 * time.Millisecond
	ch, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ch.reconnects = newReconnectLimiter(1000, time.Minute, nil)
	return ch
}

// GitHub #1644: a mail server that was away for longer than the one retry left the
// channel without a connection, and no later poll dialled again.
func TestPoll1644_DialsAgainAfterAFailedRedial(t *testing.T) {
	port, dials := deadMailServer(t)
	client := NewIMAPClient().(*emersionIMAPClient)
	client.lastCfg = IMAPDialConfig{Host: "127.0.0.1", Port: port, Username: "u", Password: "p"}
	ch := channel1644(t, port, client)
	if err := client.Reconnect(context.Background()); err == nil {
		t.Fatal("the server is dead; the redial must fail")
	}
	before := dials.Load()
	for i := 0; i < 3; i++ {
		ch.runPollCycle(context.Background())
	}
	if got := dials.Load() - before; got != 3 {
		t.Fatalf("%d dials in three polls, want 3", got)
	}
}

// The same at the start: a network that is not up yet ended the channel for
// good.
func TestStart1644_GoesOnWhenTheServerIsAway(t *testing.T) {
	port, dials := deadMailServer(t)
	ch := channel1644(t, port, NewIMAPClient())
	done := make(chan error, 1)
	go func() { done <- ch.Start(context.Background(), &captureReceiver{}) }()
	deadline := time.After(20 * time.Second)
	for dials.Load() < 3 {
		select {
		case err := <-done:
			t.Fatalf("the channel ended after %d dials: %v", dials.Load(), err)
		case <-deadline:
			t.Fatalf("%d dials, want more", dials.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := ch.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Start: %v", err)
	}
}

// refusingIMAP refuses the sign-in.
type refusingIMAP struct{ *fakeIMAP }

func (refusingIMAP) Connect(context.Context, IMAPDialConfig) error {
	return errors.New("IMAP login: NO invalid credentials")
}

func TestStart1644_ARefusedPasswordStillEndsTheChannel(t *testing.T) {
	ch := channel1644(t, 1, refusingIMAP{newFakeIMAP()})
	if err := ch.Start(context.Background(), &captureReceiver{}); err == nil {
		t.Fatal("a refused password must end the channel")
	}
}
