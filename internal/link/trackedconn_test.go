package link

import (
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testpark"
)

// blockingConn's first Close blocks until release, the descriptor still
// being torn down; later Closes return at once, as Go's own do.
type blockingConn struct {
	net.Conn
	release, entered chan struct{}
	calls            atomic.Int32
	closed           atomic.Bool // the first Close is over
}

func (c *blockingConn) Close() error {
	if c.calls.Add(1) == 1 {
		close(c.entered)
		<-c.release
		c.closed.Store(true)
	}
	return nil
}

// A second Close waits for the first to finish (F1): Unpair racing a failed
// handshake's close must not see the connection gone while its socket is
// still open.
func TestTrackedConnCloseWaits(t *testing.T) {
	s := &session{conns: map[net.Conn]struct{}{}}
	bc := &blockingConn{release: make(chan struct{}), entered: make(chan struct{})}
	let := sync.OnceFunc(func() { close(bc.release) })
	defer let()
	tc := &trackedConn{Conn: bc, s: s}
	s.conns[tc] = struct{}{}

	go tc.Close() // the handshake failure's close, stuck mid-teardown
	select {
	case <-bc.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the first Close never reached the socket")
	}
	second := make(chan bool, 1)
	go func() { tc.Close(); second <- bc.closed.Load() }()
	testpark.Wait(t, second, "sync.Mutex.Lock", "link.(*trackedConn).Close(")
	let()
	select {
	case over := <-second:
		if !over {
			t.Error("the second Close returned before the first was over")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the second Close never returned")
	}
	s.mu.Lock()
	n := len(s.conns)
	s.mu.Unlock()
	if n != 0 {
		t.Errorf("%d conns still tracked", n)
	}
}
