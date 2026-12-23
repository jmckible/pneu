package control

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/peer"
)

// stranger is an end that takes its peer for another user's.
func stranger() end {
	as := patient()
	as.uid++
	return as
}

// testClock is the time both ends' deadlines run on: it moves only by
// advance, so a test says exactly how long a handler took.
type testClock struct {
	mu   sync.Mutex
	now  time.Duration
	ends map[net.Conn]time.Duration
}

func newClock() *testClock {
	return &testClock{ends: map[net.Conn]time.Duration{}}
}

func (c *testClock) end() end { return end{uid: os.Getuid(), deadline: c.deadline} }

func (c *testClock) deadline(conn net.Conn, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ends[conn] = c.now + d
}

// advance moves the clock and returns how many ends it ran out on.
func (c *testClock) advance(d time.Duration) (expired int32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now += d
	for conn, at := range c.ends {
		if at <= c.now {
			conn.SetDeadline(time.Unix(1, 0))
			delete(c.ends, conn)
			expired++
		}
	}
	return expired
}

func (c *testClock) server(t *testing.T, h Handler) (*Server, string) {
	t.Helper()
	path := filepath.Join(sockDir(t), "pneu", "control")
	s, err := listen(path, h, c.end())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

// reloadDeadlines holds a reload to its two bounds at both ends: a handler
// running past Timeout, up to ReloadTimeout, is still acked, and one that
// hasn't answered by ReloadTimeout is pending, which isn't ErrNotRunning.
// with is a Handler whose reload runs h; send asks for it.
func reloadDeadlines(t *testing.T, with func(h func()) Handler, send func(path string, as end) error) {
	t.Helper()
	clock := newClock()
	var early, expired atomic.Int32
	_, path := clock.server(t, with(func() { early.Store(clock.advance(ReloadTimeout - time.Millisecond)) }))
	if err := send(path, clock.end()); err != nil || early.Load() != 0 {
		t.Fatalf("slow ack: %v, %d ends gave up", err, early.Load())
	}

	clock = newClock()
	gaveUp := make(chan struct{})
	srv, path := clock.server(t, with(func() {
		early.Store(clock.advance(ReloadTimeout - time.Millisecond))
		if expired.Store(clock.advance(time.Millisecond)); expired.Load() == 2 {
			<-gaveUp
		}
	}))
	err := send(path, clock.end())
	// The caller can be back before its handler has counted: the counts are
	// the handler's once it has returned.
	close(gaveUp)
	srv.Close()
	if !errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, ErrNotRunning) || early.Load() != 0 || expired.Load() != 2 {
		t.Errorf("stalled daemon: %v, %d ends gave up early and %d at ReloadTimeout", err, early.Load(), expired.Load())
	}
}

// The other tests move the deadlines by a clock of their own, so what the
// deadlines are is said here.
func TestTimeouts(t *testing.T) {
	if Timeout != 2*time.Second || ReloadTimeout != 5*time.Second || NotifyTimeout != 15*time.Second {
		t.Errorf("Timeout %v, ReloadTimeout %v, NotifyTimeout %v", Timeout, ReloadTimeout, NotifyTimeout)
	}
	// A reload may take the daemon longer than a plain command, and its ack
	// still has to cross after the longest wait for a removed peer's
	// connections (docs/client.md, peers-reload).
	if peer.CloseWait != 4*time.Second || !(Timeout < peer.CloseWait && peer.CloseWait < ReloadTimeout) {
		t.Errorf("Timeout %v < CloseWait %v < ReloadTimeout %v doesn't hold", Timeout, peer.CloseWait, ReloadTimeout)
	}
}

// ours is what puts a deadline on a real connection, at both ends: a
// caller that says nothing more is hung up on, and a daemon that doesn't
// answer is given up on, neither before its time. Only the end asked about
// has a deadline, so nothing else can end the wait.
func TestRealDeadline(t *testing.T) {
	const wait = 50 * time.Millisecond
	// Only a deadline that never comes gets as far as this.
	const never = 10 * time.Second

	t.Run("daemon", func(t *testing.T) {
		var set time.Time // written before the hang-up it is read after
		short := ours()
		short.deadline = func(c net.Conn, _ time.Duration) {
			set = time.Now()
			ours().deadline(c, wait)
		}
		path := filepath.Join(sockDir(t), "pneu", "control")
		s, err := listen(path, Handler{}, short)
		if err != nil {
			t.Fatal(err)
		}
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close() // waits for the connection, so after c's Close
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(never))
		b, err := io.ReadAll(c)
		at := time.Now()
		if err != nil || len(b) != 0 {
			t.Fatalf("a caller that said nothing: %q %v, want hung up on", b, err)
		}
		c.Close()
		s.Close()
		if d := at.Sub(set); d < wait {
			t.Errorf("the daemon hung up after %v, before its %v", d, wait)
		}
	})

	// The deadline is set once the daemon has the whole request, so it can
	// only end the read of the reply.
	t.Run("caller", func(t *testing.T) {
		conn := make(chan net.Conn, 1)
		caller := ours()
		caller.deadline = func(c net.Conn, _ time.Duration) { conn <- c }
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		defer release()
		var set time.Time
		_, path := startServer(t, Handler{Launch: func() {
			c := <-conn
			set = time.Now()
			ours().deadline(c, wait)
			defer time.AfterFunc(never, release).Stop()
			<-held
		}})
		r, err := send(path, Launch, time.Hour, caller)
		at := time.Now()
		if !errors.Is(err, os.ErrDeadlineExceeded) || !errors.Is(err, errReplyLost) {
			t.Fatalf("a daemon that doesn't answer: %q %v", r, err)
		}
		if d := at.Sub(set); d < wait {
			t.Errorf("gave up on the daemon after %v, before its %v", d, wait)
		}
	})
}
