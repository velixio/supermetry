package intakeshare

import (
	"errors"
	"io"
	"net/http"
	"os"
	"time"
)

const (
	// BodyGrace is how long a body may take whatever its size. It covers a
	// phone that loses its connection for a few seconds, and several rounds of
	// TCP retransmission (1, 2 and 4 seconds).
	BodyGrace = 10 * time.Second
	// minBodyRate is the average rate in bytes per second that a body needs
	// after that. An EDGE uplink, about the slowest in use, carries 5 to 12 KiB
	// per second.
	minBodyRate = 2 << 10
	// drainTime is how long the rest of a refused body may take to arrive, so
	// that the connection can be used again.
	drainTime = time.Second
)

// ErrTooLarge is a body over the size limit.
var ErrTooLarge = errors.New("body too large")

// Slow reports whether reading a body failed because it arrived too slowly.
func Slow(err error) bool { return errors.Is(err, os.ErrDeadlineExceeded) }

// PacedBody reads a request body and ends it with an error that Slow accepts
// when it arrives below the minimum rate. The server's own read timeout still
// limits the whole request.
type PacedBody struct {
	conn     *http.ResponseController
	body     io.Reader
	whole    io.Closer // the request's body, which body may wrap
	grace    time.Duration
	rate     int64 // bytes per second
	start    time.Time
	limit    time.Time // the server's read timeout; zero without one
	deadline time.Time // as last set
	read     int64
	off      bool // the connection has no deadlines (tests)
}

// Pace starts reading body, which is the body of r or a wrapper of it. The body
// may take grace before the minimum rate counts. The caller must call Done after
// the last read.
func Pace(w http.ResponseWriter, r *http.Request, body io.Reader, grace time.Duration) *PacedBody {
	b := &PacedBody{conn: http.NewResponseController(w), body: body, whole: r.Body, grace: grace, rate: minBodyRate, start: time.Now()}
	if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok && srv.ReadTimeout > 0 {
		b.limit = b.start.Add(srv.ReadTimeout)
	}
	return b
}

func (b *PacedBody) Read(p []byte) (int, error) {
	next := b.start.Add(b.grace + time.Duration(b.read)*time.Second/time.Duration(b.rate))
	if !b.limit.IsZero() && next.After(b.limit) {
		next = b.limit
	}
	if !b.off && !next.Equal(b.deadline) {
		b.deadline = next
		b.off = b.conn.SetReadDeadline(next) != nil
	}
	n, err := b.body.Read(p)
	b.read += int64(n)
	return n, err
}

// Pause does not count d, time that the sender was made to wait, against it.
func (b *PacedBody) Pause(d time.Duration) { b.start = b.start.Add(d) }

// Done ends reading with the error of the last read, if any, and puts the
// server's read timeout back. The server keeps reading from the connection while
// the request is handled, and an expired deadline there would cancel the request.
func (b *PacedBody) Done(err error) {
	if b.off {
		return
	}
	if err != nil {
		// The server reads the rest of a short body before it sends the answer.
		// Closing the body now makes it do that within the deadline.
		if !Slow(err) {
			_ = b.conn.SetReadDeadline(time.Now().Add(drainTime))
		}
		_ = b.whole.Close()
	}
	_ = b.conn.SetReadDeadline(b.limit)
}

// Refuse gives up on the body of a request that is refused unread, so that the
// answer does not wait for a slow sender.
func Refuse(w http.ResponseWriter, r *http.Request) {
	b := Pace(w, r, r.Body, 0)
	b.Done(errRefused)
}

var errRefused = errors.New("request refused")

// ReadGrowing appends r to buf until EOF, up to max bytes in total
// (ErrTooLarge). The buffer starts with first bytes, grows by factor as bytes
// arrive and goes straight to the full size once that would pass half of max, so
// with factor 2 the old and the new buffer together stay under 1.5 times max. reserve is
// asked for the capacity of each buffer before it is made, and release gets
// back that of the old one after the copy, and of the last one when the body is
// too large. On other errors the bytes so far are returned.
func ReadGrowing(r io.Reader, buf []byte, first, factor, max int64, reserve func(int64) error, release func(int64)) ([]byte, error) {
	empty := 0
	for {
		if len(buf) == cap(buf) {
			size := int64(cap(buf)) * factor
			if size == 0 {
				size = first
			}
			if size > max/2 {
				size = max + 1 // one more byte tells a full body from a longer one
			}
			if err := reserve(size); err != nil {
				return buf, err
			}
			grown := make([]byte, len(buf), size)
			copy(grown, buf)
			release(int64(cap(buf)))
			buf = grown
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if int64(len(buf)) > max {
			release(int64(cap(buf)))
			return nil, ErrTooLarge
		}
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return buf, err
		}
		if n > 0 {
			empty = 0
		} else if empty++; empty >= 100 {
			return buf, io.ErrNoProgress
		}
	}
}
