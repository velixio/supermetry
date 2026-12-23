package mail

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strings"
	"testing"

	"supermetry/internal/config"
)

// rejectingSMTP refuses every recipient and repeats the address, as real servers do.
func rejectingSMTP(t *testing.T) (host string, port int) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.WriteString(conn, "220 test\r\n")
				for lines := bufio.NewScanner(conn); lines.Scan(); {
					answer := "250 ok"
					if address, ok := strings.CutPrefix(lines.Text(), "RCPT TO:"); ok {
						answer = "550 5.1.1 " + address + ": Recipient address rejected"
					}
					_, _ = io.WriteString(conn, answer+"\r\n")
				}
			}()
		}
	}()
	address := listener.Addr().(*net.TCPAddr)
	return "127.0.0.1", address.Port
}

func TestManagerErrorsNameOnlyTheStep(t *testing.T) {
	host, port := rejectingSMTP(t)
	manager := newTestManager(t, config.SMTP{Host: host, Port: port, From: "supermetry@example.com"}, &memStore{})
	const to = "someone@example.test"

	err := fmt.Errorf("send password link: %w", manager.Send(context.Background(), Message{To: to, Text: "x"}))
	if err.Error() != "send password link: set SMTP recipient" || ErrorStep(err) != "set SMTP recipient" {
		t.Errorf("error %q, step %q", err, ErrorStep(err))
	}
	if detail := ErrorDetail(err); !strings.HasPrefix(detail, "send password link: set SMTP recipient: 550 ") || !strings.Contains(detail, to) {
		t.Errorf("detail %q", detail)
	}
	var answer *textproto.Error
	if !errors.As(err, &answer) || answer.Code != 550 {
		t.Errorf("the answer of the server is not in the chain of %v", err)
	}
	if err := manager.SendTest(context.Background(), to); err == nil || !strings.Contains(err.Error(), to) {
		t.Errorf("the administrator's test says %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := manager.Send(ctx, Message{To: to, Text: "x"}); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}
