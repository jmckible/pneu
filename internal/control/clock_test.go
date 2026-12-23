package control

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// stranger is an end that takes its peer for another user's.
func stranger() end {
	as := ours()
	as.uid++
	return as
}

// testClock is the time both ends' deadlines run on: it moves only by
// advance, so a test says exactly how long a handler took.
type testClock struct {
	set  chan struct{} // one for each deadline set
	mu   sync.Mutex
	now  time.Duration
	ends map[net.Conn]time.Duration
}

func newClock() *testClock {
	return &testClock{set: make(chan struct{}, 16), ends: map[net.Conn]time.Duration{}}
}

func (c *testClock) end() end { return end{uid: os.Getuid(), deadline: c.deadline} }

func (c *testClock) deadline(conn net.Conn, d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ends[conn] = c.now + d
	c.set <- struct{}{}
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
	_, path = clock.server(t, with(func() {
		early.Store(clock.advance(ReloadTimeout - time.Millisecond))
		if expired.Store(clock.advance(time.Millisecond)); expired.Load() == 2 {
			<-gaveUp
		}
	}))
	err := send(path, clock.end())
	if !errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, ErrNotRunning) || early.Load() != 0 || expired.Load() != 2 {
		t.Errorf("stalled daemon: %v, %d ends gave up early and %d at ReloadTimeout", err, early.Load(), expired.Load())
	}
	close(gaveUp)
}
