package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	stdmail "net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/config"
)

type smtpSender struct {
	config config.SMTP
	// rootCAs overrides the system roots; tests use it to trust a throwaway
	// certificate without ever disabling verification.
	rootCAs *x509.CertPool
	limits  sendLimits
}

// sendLimits end the delivery to a mail server that is stuck. An earlier
// deadline of the caller wins.
type sendLimits struct {
	// step is the longest wait without any progress.
	step time.Duration
	// total is for the whole email, from connecting to the answer after it.
	total time.Duration
	// quit is for the goodbye after the server has taken the email.
	quit time.Duration
}

var defaultLimits = sendLimits{step: 30 * time.Second, total: 2 * time.Minute, quit: 5 * time.Second}

// RequestTimeout is for an email that somebody waits for in the browser. The
// answer must come before the server's own limit for a request, 60 seconds by
// default.
const RequestTimeout = 45 * time.Second

// NewSMTP creates a sender backed by net/smtp. An empty host disables email.
func NewSMTP(cfg config.SMTP) Sender {
	return newSMTPSender(cfg, nil)
}

func newSMTPSender(cfg config.SMTP, rootCAs *x509.CertPool) *smtpSender {
	return &smtpSender{config: cfg, rootCAs: rootCAs, limits: defaultLimits}
}

func (s *smtpSender) Enabled() bool { return s.config.Host != "" }

func (s *smtpSender) Send(ctx context.Context, message Message) error {
	if !s.Enabled() {
		return errors.New("SMTP is not configured")
	}
	if s.config.User != "" && !s.config.StartTLS && !s.config.ImplicitTLS {
		return errors.New("SMTP authentication requires STARTTLS or implicit TLS")
	}
	if strings.ContainsAny(s.config.From, "\r\n") {
		return errors.New("parse SMTP from address: line breaks are not allowed")
	}
	from, err := stdmail.ParseAddress(s.config.From)
	if err != nil {
		return fmt.Errorf("parse SMTP from address: %w", err)
	}
	if strings.ContainsAny(message.To, "\r\n") {
		return errors.New("parse SMTP recipient: line breaks are not allowed")
	}
	to, err := stdmail.ParseAddress(message.To)
	if err != nil {
		return fmt.Errorf("parse SMTP recipient: %w", err)
	}

	port := s.config.Port
	if port == 0 {
		port = 587
	}
	address := net.JoinHostPort(s.config.Host, strconv.Itoa(port))
	ctx, cancel := context.WithTimeout(ctx, s.limits.total)
	defer cancel()
	rawConn, err := (&net.Dialer{Timeout: s.limits.step}).DialContext(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("connect SMTP: %w", err)
	}
	defer func() { _ = rawConn.Close() }()
	limited := newLimitedConn(ctx, rawConn, s.limits.step)
	stopCancel := context.AfterFunc(ctx, limited.stop)
	defer stopCancel()
	var conn net.Conn = limited
	if s.config.ImplicitTLS {
		// SMTPS: TLS from the first byte; the certificate is always verified.
		tlsConn := tls.Client(limited, s.tlsConfig())
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("start SMTP TLS: %w", err)
		}
		conn = tlsConn
	}

	client, err := smtp.NewClient(conn, s.config.Host)
	if err != nil {
		return fmt.Errorf("create SMTP client: %w", err)
	}
	// Announce a real host name: the client's default, "localhost", makes some
	// providers hold the message for a minute or more.
	hello := s.config.Hello
	if hello == "" {
		hello = config.SMTPHelloName("", "", s.config.From)
	}
	if err := client.Hello(hello); err != nil {
		return fmt.Errorf("SMTP greeting: %w", err)
	}
	if s.config.StartTLS && !s.config.ImplicitTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("SMTP server does not support STARTTLS")
		}
		if err := client.StartTLS(s.tlsConfig()); err != nil {
			return fmt.Errorf("start SMTP TLS: %w", err)
		}
	}
	if s.config.User != "" {
		if err := client.Auth(smtp.PlainAuth("", s.config.User, s.config.Pass, s.config.Host)); err != nil {
			return fmt.Errorf("authenticate SMTP: %w", err)
		}
	}
	if err := client.Mail(from.Address); err != nil {
		return fmt.Errorf("set SMTP sender: %w", err)
	}
	if err := client.Rcpt(to.Address); err != nil {
		return fmt.Errorf("set SMTP recipient: %w", err)
	}
	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("open SMTP message: %w", err)
	}
	data := renderMessage(s.config.From, hello, message, time.Now())
	if _, err := writer.Write(data); err != nil {
		return fmt.Errorf("write SMTP message: %w", err)
	}
	// Some servers check the whole email before they answer. Giving up here
	// can send it twice, so only the limit for the whole email applies.
	limited.setStep(s.limits.total)
	if err := writer.Close(); err != nil {
		return fmt.Errorf("finish SMTP message: %w", err)
	}
	// The server has taken the email. A failed goodbye does not change that,
	// and reporting it would send the email again.
	limited.setStep(s.limits.quit)
	_ = client.Quit()
	return nil
}

func (s *smtpSender) tlsConfig() *tls.Config {
	return &tls.Config{ServerName: s.config.Host, MinVersion: tls.VersionTLS12, RootCAs: s.rootCAs}
}

// sendSteps are the prefixes smtp.go puts on its errors, one per step.
var sendSteps = []string{
	"SMTP is not configured", "SMTP authentication requires", "parse SMTP from address", "parse SMTP recipient",
	"connect SMTP", "start SMTP TLS", "create SMTP client", "SMTP greeting",
	"SMTP server does not support STARTTLS", "authenticate SMTP", "set SMTP sender", "set SMTP recipient",
	"open SMTP message", "write SMTP message", "finish SMTP message", "load SMTP settings",
}

// SendError is a failed delivery whose text is only the step that failed, see
// ErrorStep. It wraps the whole error.
type SendError struct {
	cause error
	// user and to are what PublicDetail takes out.
	user, to string
}

func (e *SendError) Error() string { return ErrorStep(e.cause) }

func (e *SendError) Unwrap() error { return e.cause }

// ErrorDetail returns the text of err with the whole answer of the mail server.
// It can contain a recipient address, so it must not be logged.
func ErrorDetail(err error) string {
	text := err.Error()
	var failed *SendError
	if errors.As(err, &failed) {
		text = strings.Replace(text, failed.Error(), failed.cause.Error(), 1)
	}
	return text
}

// TimedOut reports whether err is an email that failed because the mail server did
// not answer in time.
func TimedOut(err error) bool {
	var failed *SendError
	if !errors.As(err, &failed) {
		return false
	}
	var network net.Error
	return errors.Is(failed.cause, context.DeadlineExceeded) || errors.As(failed.cause, &network) && network.Timeout()
}

// MaybeSent reports whether err leaves open that the mail server has taken the
// email: the whole of it was sent, but no answer came.
func MaybeSent(err error) bool {
	var answer *textproto.Error
	return ErrorStep(err) == "finish SMTP message" && !errors.As(err, &answer)
}

// Refused reports whether another try is no use: the mail server refused the email for
// good, or it cannot be sent as it is.
func Refused(err error) bool {
	switch ErrorStep(err) {
	case "SMTP is not configured", "SMTP authentication requires", "parse SMTP from address", "parse SMTP recipient":
		return true
	}
	var answer *textproto.Error
	return errors.As(err, &answer) && answer.Code >= 500
}

// ErrorStep returns the step an SMTP send error names ("connect SMTP",
// "authenticate SMTP", ...) without the detail after it, or "unknown step".
// Server replies can echo a recipient address, so callers that keep personal
// data out of logs record the step instead of the whole error.
func ErrorStep(err error) string {
	if err == nil {
		return ""
	}
	var failed *SendError
	if errors.As(err, &failed) {
		err = failed.cause
	}
	message := err.Error()
	for _, step := range sendSteps {
		if strings.HasPrefix(message, step) {
			return step
		}
	}
	return "unknown step"
}

func renderMessage(from, hello string, message Message, now time.Time) []byte {
	var data bytes.Buffer
	fmt.Fprintf(&data, "From: %s\r\n", from)
	fmt.Fprintf(&data, "To: %s\r\n", message.To)
	// Date and Message-ID are required or expected of every message; filters score a message without them as suspicious.
	fmt.Fprintf(&data, "Date: %s\r\n", now.UTC().Format(time.RFC1123Z))
	fmt.Fprintf(&data, "Message-ID: <%s@%s>\r\n", messageIDToken(), hello)
	fmt.Fprintf(&data, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", sanitizeHeader(message.Subject)))
	data.WriteString("MIME-Version: 1.0\r\n")
	if message.HTML == "" {
		data.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
		data.WriteString("Content-Transfer-Encoding: 8bit\r\n\r\n")
		data.WriteString(message.Text)
		return data.Bytes()
	}
	const boundary = "supermetry-alternative-boundary"
	fmt.Fprintf(&data, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", boundary)
	// Quoted-printable keeps every line under the 998-byte SMTP limit; the
	// branded HTML has long inline-styled lines.
	writePart(&data, boundary, "text/plain", message.Text)
	writePart(&data, boundary, "text/html", message.HTML)
	fmt.Fprintf(&data, "--%s--\r\n", boundary)
	return data.Bytes()
}

func writePart(data *bytes.Buffer, boundary, contentType, body string) {
	fmt.Fprintf(data, "--%s\r\nContent-Type: %s; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n", boundary, contentType)
	encoder := quotedprintable.NewWriter(data)
	_, _ = encoder.Write([]byte(body))
	_ = encoder.Close()
	data.WriteString("\r\n")
}

// messageIDToken is 16 random bytes in hex: unique per message.
func messageIDToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

func sanitizeHeader(value string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(value)
}
