//go:build e2e_http || e2e_ui

package testbed

import (
	"io"
	"net"
	"sync"
	"testing"
)

// Wire is a TCP connection between the daemon and a service, such as its
// database, that a test can cut and mend. It touches only what passes it.
type Wire struct {
	Port string // on 127.0.0.1

	mu    sync.Mutex
	cut   bool
	conns map[net.Conn]bool
}

// NewWire starts one for a test, to a service on 127.0.0.1.
func NewWire(t testing.TB, servicePort string) *Wire {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	w := &Wire{Port: port, conns: map[net.Conn]bool{}}
	t.Cleanup(func() { _ = l.Close(); w.Cut() })
	go func() {
		for {
			here, err := l.Accept()
			if err != nil {
				return
			}
			go w.carry(here, "127.0.0.1:"+servicePort)
		}
	}()
	return w
}

func (w *Wire) carry(here net.Conn, target string) {
	defer func() { _ = here.Close() }()
	there, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	defer func() { _ = there.Close() }()
	w.mu.Lock()
	if w.cut {
		w.mu.Unlock()
		return
	}
	w.conns[here], w.conns[there] = true, true
	w.mu.Unlock()
	go func() { _, _ = io.Copy(there, here); _ = there.Close() }()
	_, _ = io.Copy(here, there)
	w.mu.Lock()
	delete(w.conns, here)
	delete(w.conns, there)
	w.mu.Unlock()
}

// Cut ends every connection and lets no new one through until Mend. It returns
// how many it ended.
func (w *Wire) Cut() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cut = true
	n := len(w.conns) / 2
	for c := range w.conns {
		_ = c.Close()
	}
	return n
}

// Mend lets connections through again.
func (w *Wire) Mend() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cut = false
}
