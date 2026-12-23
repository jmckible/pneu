package testmem

import (
	"net"
	"runtime/debug"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Limit is how long a bubble may run on the real clock.
const Limit = 2 * time.Minute

// Bubble is synctest.Test with a watchdog on the real clock. Every guard
// inside a bubble is on its fake clock, which stops for good if a goroutine
// waits on a mutex, a system call or a real socket, and runs on unseen
// under a test that waits, unguarded, beside a ticker. Neither can be ended
// from outside, so past Limit the test binary panics with every goroutine's
// stack, as go test's own timeout would, minutes sooner and by name.
func Bubble(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	name := t.Name()
	dog := time.AfterFunc(Limit, func() {
		debug.SetTraceback("all")
		panic(name + ": its bubble is still running after " + Limit.String())
	})
	defer dog.Stop()
	synctest.Test(t, f)
}

// Watched is a connection that notes how reading it ended, for a test of
// who closed it, and exactly when: io.EOF is the far side's close, and
// os.ErrDeadlineExceeded this side's own deadline. Something has to be
// reading it, as TLS and net/http always are.
type Watched struct {
	net.Conn
	once  sync.Once
	ended chan struct{}
	at    time.Time
	err   error
}

// Watch is nc, watched.
func Watch(nc net.Conn) *Watched { return &Watched{Conn: nc, ended: make(chan struct{})} }

func (w *Watched) Read(b []byte) (int, error) {
	n, err := w.Conn.Read(b)
	if err != nil {
		w.once.Do(func() {
			w.at, w.err = time.Now(), err
			close(w.ended)
		})
	}
	return n, err
}

// Ended is closed at the first read that failed.
func (w *Watched) Ended() <-chan struct{} { return w.ended }

// End waits for Ended, and is when that read failed, and how.
func (w *Watched) End() (time.Time, error) {
	<-w.ended
	return w.at, w.err
}
