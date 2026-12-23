package mail

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supermetry/internal/config"
)

// scriptedSMTP answers like a mail server until the step it is told to stop at.
// Then it keeps the connection open and says nothing.
type scriptedSMTP struct {
	stopAt string        // "connect", "EHLO", "STARTTLS", "AUTH", "body", "end", "QUIT" or ""
	delay  time.Duration // before each answer
	tls    *tls.Config
	queued atomic.Int32
	sent   chan struct{} // closed by the test when Send has returned
	closed chan struct{} // the client has closed the connection
}

func (s *scriptedSMTP) start(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	s.closed = make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer close(s.closed)
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		s.serve(conn)
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func (s *scriptedSMTP) serve(raw net.Conn) {
	conn := raw
	silent := func() { _, _ = io.Copy(io.Discard, raw) }
	reader := bufio.NewReader(conn)
	write := func(line string) {
		time.Sleep(s.delay)
		_, _ = conn.Write([]byte(line + "\r\n"))
	}
	if s.stopAt == "connect" {
		silent()
		return
	}
	write("220 test ESMTP")
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		command, _, _ := strings.Cut(strings.TrimSpace(line), " ")
		if command == s.stopAt {
			silent()
			return
		}
		switch command {
		case "EHLO":
			if s.tls != nil && conn == raw {
				write("250-test\r\n250 STARTTLS")
			} else {
				write("250-test\r\n250 AUTH PLAIN")
			}
		case "STARTTLS":
			write("220 go ahead")
			if s.stopAt == "handshake" {
				silent()
				return
			}
			secure := tls.Server(raw, s.tls)
			conn, reader = secure, bufio.NewReader(secure)
		case "AUTH":
			write("235 ok")
		case "DATA":
			write("354 go")
			if s.stopAt == "body" {
				// Takes nothing more, so that the buffers of the connection fill up.
				<-s.sent
				silent()
				return
			}
			for line != ".\r\n" {
				if line, err = reader.ReadString('\n'); err != nil {
					return
				}
			}
			if s.stopAt == "end" {
				silent()
				return
			}
			s.queued.Add(1)
			write("250 queued")
		case "QUIT":
			write("221 bye")
			return
		default:
			write("250 ok")
		}
	}
}

func (s *scriptedSMTP) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-s.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the connection was left open")
	}
}

func TestStuckMailServerEndsTheDelivery(t *testing.T) {
	cert, roots := testCert(t, "127.0.0.1")
	large := strings.Repeat(strings.Repeat("x", 70)+"\r\n", 300_000)
	for _, test := range []struct {
		stopAt, step, text string
		tls                bool
	}{
		{stopAt: "connect", step: "create SMTP client"},
		{stopAt: "EHLO", step: "SMTP greeting"},
		{stopAt: "handshake", step: "start SMTP TLS", tls: true},
		{stopAt: "AUTH", step: "authenticate SMTP", tls: true},
		{stopAt: "MAIL", step: "set SMTP sender", tls: true}, // after the sign-in
		{stopAt: "RCPT", step: "set SMTP recipient"},
		{stopAt: "DATA", step: "open SMTP message"},
		{stopAt: "body", step: "write SMTP message", text: large},
		{stopAt: "body", step: "write SMTP message", text: large, tls: true},
	} {
		name := test.stopAt
		if test.tls {
			name += " with TLS"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := &scriptedSMTP{stopAt: test.stopAt, sent: make(chan struct{})}
			cfg := config.SMTP{}
			if test.tls {
				server.tls = &tls.Config{Certificates: []tls.Certificate{cert}}
				cfg.StartTLS, cfg.User, cfg.Pass = true, "u", "p"
			}
			cfg.Port = server.start(t)
			sender := testSender(cfg, roots)
			sender.limits = sendLimits{step: 300 * time.Millisecond, total: time.Minute, quit: time.Second}
			started := time.Now()
			err := sender.Send(context.Background(), Message{To: "a@example.com", Subject: "S", Text: test.text + "x"})
			close(server.sent)
			if got := ErrorStep(err); got != test.step {
				t.Fatalf("step = %q (%v), want %q", got, err, test.step)
			}
			if took := time.Since(started); took < 300*time.Millisecond || took > 5*time.Second {
				t.Fatalf("ended after %s", took)
			}
			server.waitClosed(t)
			if server.queued.Load() != 0 {
				t.Fatal("the server took the email")
			}
		})
	}
}

func TestSilentTLSServerEndsTheDelivery(t *testing.T) {
	server := &scriptedSMTP{stopAt: "connect"}
	sender := testSender(config.SMTP{Port: server.start(t), ImplicitTLS: true}, nil)
	sender.limits = sendLimits{step: 200 * time.Millisecond, total: time.Minute}
	if err := sender.Send(context.Background(), Message{To: "a@example.com"}); ErrorStep(err) != "start SMTP TLS" {
		t.Fatalf("error = %v", err)
	}
	server.waitClosed(t)
}

// The answer after the email may take longer than a step.
func TestAnswerAfterTheEmailHasTheWholeLimit(t *testing.T) {
	server := &scriptedSMTP{stopAt: "end"}
	sender := testSender(config.SMTP{Port: server.start(t)}, nil)
	sender.limits = sendLimits{step: time.Second, total: 3 * time.Second}
	started := time.Now()
	err := sender.Send(context.Background(), Message{To: "a@example.com", Text: "x"})
	if ErrorStep(err) != "finish SMTP message" {
		t.Fatalf("error = %v", err)
	}
	if took := time.Since(started); took < 2900*time.Millisecond || took > 10*time.Second {
		t.Fatalf("ended after %s", took)
	}
	server.waitClosed(t)
}

func TestSlowMailServerStillGetsTheEmail(t *testing.T) {
	// Seven answers: together far longer than one step.
	server := &scriptedSMTP{delay: 250 * time.Millisecond}
	sender := testSender(config.SMTP{Port: server.start(t)}, nil)
	sender.limits = sendLimits{step: time.Second, total: time.Minute, quit: time.Second}
	started := time.Now()
	if err := sender.Send(context.Background(), Message{To: "a@example.com", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took < time.Second {
		t.Fatalf("took only %s, so the test shows nothing", took)
	}
	if server.queued.Load() != 1 {
		t.Fatal("the server has no email")
	}
}

func TestWholeEmailHasALimit(t *testing.T) {
	for name, limit := range map[string]struct {
		total  time.Duration
		caller time.Duration
	}{
		"own":                         {total: 500 * time.Millisecond, caller: time.Minute},
		"a shorter one of the caller": {total: time.Minute, caller: 500 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			// Each answer is in time, all of them together are not.
			server := &scriptedSMTP{delay: 200 * time.Millisecond}
			sender := testSender(config.SMTP{Port: server.start(t)}, nil)
			sender.limits = sendLimits{step: 20 * time.Second, total: limit.total, quit: time.Second}
			ctx, cancel := context.WithTimeout(context.Background(), limit.caller)
			defer cancel()
			started := time.Now()
			if err := sender.Send(ctx, Message{To: "a@example.com", Text: "x"}); err == nil {
				t.Fatal("the email was sent after the limit")
			}
			if took := time.Since(started); took > 5*time.Second {
				t.Fatalf("ended after %s", took)
			}
			server.waitClosed(t)
			if server.queued.Load() != 0 {
				t.Fatal("the server took the email")
			}
		})
	}
}

// The server has the email, so an error would send it a second time.
func TestEmailCountsAsSentWithoutAGoodbye(t *testing.T) {
	server := &scriptedSMTP{stopAt: "QUIT"}
	sender := testSender(config.SMTP{Port: server.start(t)}, nil)
	sender.limits = sendLimits{step: 20 * time.Second, total: time.Minute, quit: 200 * time.Millisecond}
	started := time.Now()
	if err := sender.Send(context.Background(), Message{To: "a@example.com", Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("ended after %s", took)
	}
	server.waitClosed(t)
	if server.queued.Load() != 1 {
		t.Fatal("the server has no email")
	}
}

func TestCancelEndsEveryStepAtOnce(t *testing.T) {
	cert, roots := testCert(t, "127.0.0.1")
	for _, stopAt := range []string{"connect", "EHLO", "handshake", "MAIL", "end"} {
		t.Run(stopAt, func(t *testing.T) {
			t.Parallel()
			server := &scriptedSMTP{stopAt: stopAt, tls: &tls.Config{Certificates: []tls.Certificate{cert}}}
			sender := testSender(config.SMTP{Port: server.start(t), StartTLS: true, User: "u", Pass: "p"}, roots)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- sender.Send(ctx, Message{To: "a@example.com", Text: "x"}) }()
			time.Sleep(500 * time.Millisecond) // it waits for the answer now
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("the email counts as sent")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("Send did not stop")
			}
			server.waitClosed(t)
		})
	}
}

func TestDefaultLimits(t *testing.T) {
	sender := NewSMTP(config.SMTP{Host: "mail.example.com"}).(*smtpSender)
	if sender.limits != defaultLimits || defaultLimits.step <= 0 || defaultLimits.total <= defaultLimits.step || defaultLimits.quit <= 0 {
		t.Fatalf("limits = %+v", sender.limits)
	}
}
