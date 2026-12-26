package testpg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Link stands between a pool and the database, so that a test can take the database away.
type Link struct {
	mu   sync.Mutex
	down bool
	open map[*linkedConn]bool
	skip int // how many times a message of arm or mute may still pass
	arm  []byte
	cuts int
	off  bool // the database stays away after the cut
	mute []byte
	late bool       // the message at mute still reaches the database
	told func()     // called once when a connection falls silent at mute
	soon bool       // the database notices the next silent connection as keepalives would
	lost []net.Conn // silent ones that the client has closed; the database does not know it
	dial pgconn.DialFunc
}

// Messages for Cut.
var (
	Begin    = []byte("begin")
	Commit   = []byte("commit\x00")
	CopyDone = []byte{'c', 0, 0, 0, 4} // the end of a COPY, which commits when it has no transaction around it
)

// Linked returns a second pool to the database of pool, over a Link.
func Linked(t testing.TB, pool *pgxpool.Pool) (*pgxpool.Pool, *Link) {
	t.Helper()
	config := pool.Config()
	l := &Link{open: map[*linkedConn]bool{}, dial: config.ConnConfig.DialFunc}
	config.ConnConfig.DialFunc = l.connect
	config.PingTimeout = 3 * time.Second // as db.Open sets it
	linked, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		l.hangUp()
		linked.Close()
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, c := range l.lost {
			_ = c.Close()
		}
	})
	return linked, l
}

// hangUp ends the wait of silent connections. The pool closes them in the background and
// would otherwise wait 15 seconds for an answer to each.
func (l *Link) hangUp() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.open {
		if c.silent.Load() {
			_ = c.nothing.Close()
		}
	}
}

// Set takes the database away, or brings it back.
func (l *Link) Set(down bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = down
	if down {
		for c := range l.open {
			_ = c.Conn.Close()
		}
		clear(l.open)
	}
}

// Cut ends the connection that sends message next. The database has done what the message
// says, but its answer is lost.
func (l *Link) Cut(message []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.arm = message
}

// Skip lets the first n messages pass that the next Cut, CutOff or SilenceAt is about.
func (l *Link) Skip(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.skip = n
}

// hits tells whether p has the message, and it is the one to act at.
func (l *Link) hits(p, message []byte) bool {
	if message == nil || !bytes.Contains(p, message) {
		return false
	}
	if l.skip > 0 {
		l.skip--
		return false
	}
	return true
}

// CutOff is Cut, and the database stays away until Set(false).
func (l *Link) CutOff(message []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.arm, l.off = message, true
}

// SilenceAt makes the connection that sends message next silent from then on, message
// included: what either side sends vanishes, and neither learns that the other one is gone.
// New connections work.
func (l *Link) SilenceAt(message []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mute = message
}

// SilenceAfter is SilenceAt, but message still reaches the database: only the answer vanishes.
func (l *Link) SilenceAfter(message []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mute, l.late = message, true
}

// WhenSilent calls told once, when the connection that SilenceAt waits for falls silent.
func (l *Link) WhenSilent(told func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.told = told
}

// silentCopy is when the database gives up a silent client that it waits for, by the
// keepalives that the writers ask for. The operating system answers those of a test.
const silentCopy = 25 * time.Second

// SilenceDuringCopy is SilenceAt for the end of a COPY. The database ends that connection
// after 25 seconds, because the limit for idle transactions does not count during a COPY.
func (l *Link) SilenceDuringCopy() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.mute, l.soon = CopyDone, true
}

// Silence makes all connections of this moment silent.
func (l *Link) Silence() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.open {
		c.silence()
	}
}

// Cuts is how many connections Cut has ended.
func (l *Link) Cuts() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cuts
}

func (l *Link) connect(ctx context.Context, network, addr string) (net.Conn, error) {
	refused := errors.New("refused by the test")
	l.mu.Lock()
	down := l.down
	l.mu.Unlock()
	if down {
		return nil, refused
	}
	c, err := l.dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.down {
		_ = c.Close()
		return nil, refused
	}
	linked := &linkedConn{Conn: c, l: l}
	linked.nothing, linked.far = net.Pipe()
	l.open[linked] = true
	return linked, nil
}

type linkedConn struct {
	net.Conn
	l       *Link
	cut     atomic.Bool
	silent  atomic.Bool
	nothing net.Conn // read instead when silent: only a deadline or Close ends that
	far     net.Conn
}

// silence wakes a Read that is waiting for the database, so that it waits for nothing.
func (c *linkedConn) silence() {
	c.silent.Store(true)
	_ = c.Conn.SetReadDeadline(time.Now())
}

func (c *linkedConn) SetDeadline(t time.Time) error {
	_ = c.nothing.SetDeadline(t)
	return c.Conn.SetDeadline(t)
}

func (c *linkedConn) SetReadDeadline(t time.Time) error {
	_ = c.nothing.SetReadDeadline(t)
	return c.Conn.SetReadDeadline(t)
}

func (c *linkedConn) Close() error {
	_ = c.nothing.Close()
	c.l.mu.Lock()
	defer c.l.mu.Unlock()
	delete(c.l.open, c)
	if c.silent.Load() {
		c.l.lost = append(c.l.lost, c.Conn)
		return nil
	}
	return c.Conn.Close()
}

func (c *linkedConn) Write(p []byte) (int, error) {
	c.l.mu.Lock()
	if c.l.hits(p, c.l.arm) {
		c.l.arm = nil
		c.cut.Store(true)
	}
	if c.l.hits(p, c.l.mute) {
		c.l.mute = nil
		if c.l.late {
			c.l.late = false
			_, _ = c.Conn.Write(p)
		}
		c.silence()
		if c.l.told != nil {
			c.l.told()
			c.l.told = nil
		}
		if c.l.soon {
			c.l.soon = false
			time.AfterFunc(silentCopy, func() { _ = c.Conn.Close() })
		}
	}
	c.l.mu.Unlock()
	if c.silent.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (c *linkedConn) Read(p []byte) (int, error) {
	if c.silent.Load() {
		return c.nothing.Read(p)
	}
	n, err := c.Conn.Read(p)
	if c.silent.Load() {
		return c.nothing.Read(p)
	}
	if err == nil && c.cut.CompareAndSwap(true, false) { // the database has answered
		_ = c.Close()
		c.l.mu.Lock()
		c.l.cuts++
		c.l.down = c.l.down || c.l.off
		c.l.off = false
		c.l.mu.Unlock()
		return 0, io.ErrUnexpectedEOF
	}
	return n, err
}
