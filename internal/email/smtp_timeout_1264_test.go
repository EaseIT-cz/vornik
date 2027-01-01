package email

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// smtpServer answers one connection with serve and returns its sender, which
// waits at most idle for the server.
func smtpServer(t *testing.T, idle time.Duration, serve func(net.Conn)) *netSMTPSender {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		serve(conn)
	}()
	addr := ln.Addr().(*net.TCPAddr)
	s := NewNetSMTPSender("127.0.0.1", addr.Port, "user", "pass").(*netSMTPSender)
	s.idle = idle
	return s
}

func sendWithin(ctx context.Context, t *testing.T, s *netSMTPSender) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- s.Send(ctx, SMTPSendRequest{From: "a@example.com", To: []string{"b@example.com"}, Payload: []byte("Subject: x\r\n\r\nhi\r\n")})
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("Send still waits for the server after 5 s")
		return nil
	}
}

// GitHub #1264: smtp.SendMail has no deadline, so a mail server that accepted
// the connection and then said nothing held up every reminder, which are sent
// one by one.
//
// Found at: review of #1258, by reading.
func TestSMTPSend_1264_ASilentServerEndsTheSend(t *testing.T) {
	forever := func(c net.Conn) { _, _ = c.Read(make([]byte, 1)) }

	if err := sendWithin(context.Background(), t, smtpServer(t, 50*time.Millisecond, forever)); err == nil {
		t.Error("a silent server: Send returned no error")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := sendWithin(ctx, t, smtpServer(t, time.Hour, forever)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the caller's deadline passed: Send = %v", err)
	}
}

// mailServer speaks SMTP on c: it waits for accept before it takes the message
// and never answers QUIT. With cert it offers STARTTLS. Each command it
// receives goes to got, then the message.
func mailServer(c net.Conn, accept time.Duration, cert *tls.Certificate, got chan<- string) {
	r := bufio.NewReader(c)
	say := func(line string) { _, _ = fmt.Fprintf(c, "%s\r\n", line) }
	say("220 test")
	var body strings.Builder
	secure := false
	for inData := false; ; {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		if inData && line != ".\r\n" {
			body.WriteString(line)
			continue
		}
		if !inData {
			got <- strings.Fields(line)[0]
		}
		switch {
		case inData:
			inData = false
			time.Sleep(accept)
			got <- body.String()
			say("250 accepted")
		case strings.HasPrefix(line, "EHLO"):
			say("250-test")
			if cert != nil && !secure {
				say("250-STARTTLS")
			}
			say("250 AUTH PLAIN")
		case strings.HasPrefix(line, "STARTTLS"):
			say("220 go")
			c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*cert}})
			r, secure = bufio.NewReader(c), true
		case strings.HasPrefix(line, "AUTH"):
			say("235 ok")
		case strings.HasPrefix(line, "DATA"):
			inData = true
			say("354 go")
		case strings.HasPrefix(line, "QUIT"):
			_, _ = r.ReadString('\n')
			return
		default:
			say("250 ok")
		}
	}
}

// A server that has the message must not make the send fail, or the caller
// sends it a second time: neither while it scans the message, nor by silence
// at QUIT.
func TestSMTPSend_1264_AnAcceptedMessageIsNotAFailure(t *testing.T) {
	const idle = 200 * time.Millisecond
	got := make(chan string, 20)
	s := smtpServer(t, idle, func(c net.Conn) { mailServer(c, 3*idle, nil, got) })
	if err := sendWithin(context.Background(), t, s); err != nil {
		t.Fatalf("Send = %v, want nil: the server accepted the message", err)
	}
}

// The password goes only to a server whose certificate is good.
func TestSMTPSend_1264_StartTLSIsVerified(t *testing.T) {
	web := httptest.NewUnstartedServer(nil)
	web.StartTLS() // for its certificate, valid for 127.0.0.1
	defer web.Close()
	cert := web.TLS.Certificates[0]
	roots := x509.NewCertPool()
	roots.AddCert(web.Certificate())

	for name, trusted := range map[string]bool{"trusted": true, "unknown": false} {
		got := make(chan string, 20)
		s := smtpServer(t, 2*time.Second, func(c net.Conn) { mailServer(c, 0, &cert, got) })
		if trusted {
			s.tls.RootCAs = roots
		}
		err := sendWithin(context.Background(), t, s)
		var seen []string
		for len(got) > 0 {
			seen = append(seen, <-got)
		}
		if (err == nil) != trusted {
			t.Errorf("%s certificate: Send = %v", name, err)
		}
		if slices.Contains(seen, "AUTH") != trusted || !slices.Contains(seen, "STARTTLS") {
			t.Errorf("%s certificate: the server saw %q", name, seen)
		}
	}
}
