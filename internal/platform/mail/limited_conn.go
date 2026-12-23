package mail

import (
	"context"
	"net"
	"sync"
	"time"
)

// limitedConn ends a read or write that makes no progress for the step limit,
// and everything at the deadline of its context. After the first error or stop
// it stays unusable, so no later step waits again.
type limitedConn struct {
	net.Conn
	end time.Time

	mu      sync.Mutex
	step    time.Duration
	stopped bool
}

func newLimitedConn(ctx context.Context, conn net.Conn, step time.Duration) *limitedConn {
	end, _ := ctx.Deadline()
	return &limitedConn{Conn: conn, end: end, step: step}
}

func (c *limitedConn) Read(p []byte) (int, error) {
	c.extend()
	n, err := c.Conn.Read(p)
	if err != nil {
		c.stop()
	}
	return n, err
}

func (c *limitedConn) Write(p []byte) (int, error) {
	c.extend()
	n, err := c.Conn.Write(p)
	if err != nil {
		c.stop()
	}
	return n, err
}

func (c *limitedConn) setStep(step time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.step = step
}

// stop ends a waiting read or write at once.
func (c *limitedConn) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	_ = c.Conn.SetDeadline(time.Unix(1, 0))
}

func (c *limitedConn) extend() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	deadline := time.Now().Add(c.step)
	if !c.end.IsZero() && c.end.Before(deadline) {
		deadline = c.end
	}
	_ = c.Conn.SetDeadline(deadline)
}

// The deadlines belong to limitedConn. crypto/tls sets one of its own when it
// closes, which would let a stopped connection wait again.
func (c *limitedConn) SetDeadline(time.Time) error      { return nil }
func (c *limitedConn) SetReadDeadline(time.Time) error  { return nil }
func (c *limitedConn) SetWriteDeadline(time.Time) error { return nil }
