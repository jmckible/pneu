package testmem

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/testpark"
)

func pair(t *testing.T) (client, server net.Conn) {
	t.Helper()
	n := New()
	ln, err := n.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	client, err = n.Dial(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err = ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if client.RemoteAddr().String() != ln.Addr().String() || server.RemoteAddr().String() != client.LocalAddr().String() {
		t.Fatalf("addresses %v %v", client.RemoteAddr(), server.RemoteAddr())
	}
	ln.Close()
	if _, err := n.Dial(context.Background(), "tcp", ln.Addr().String()); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("dialed a closed listener: %v", err)
	}
	return client, server
}

// What the tests over this network rely on a socket for: a deadline ends a
// read and a write that wait, exactly when it says; a peer's close is EOF
// after what it wrote; one's own close ends a read that waits.
func TestConn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, s := pair(t)
		start := time.Now()
		c.SetReadDeadline(start.Add(time.Second))
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != time.Second {
			t.Fatalf("read: %v after %v", err, time.Since(start))
		}
		c.SetWriteDeadline(start.Add(3 * time.Second))
		n, err := c.Write(make([]byte, Buffer+1))
		if n != Buffer || !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != 3*time.Second {
			t.Fatalf("write to a peer that doesn't read: %d %v after %v", n, err, time.Since(start))
		}
		c.SetDeadline(time.Time{})
		s.Write([]byte("last"))
		s.Close()
		if b, err := io.ReadAll(c); string(b) != "last" || err != nil {
			t.Fatalf("%q %v", b, err)
		}
		if _, err := c.Write([]byte("x")); !errors.Is(err, syscall.EPIPE) {
			t.Fatalf("write to a closed peer: %v", err)
		}
		c, s = pair(t)
		defer s.Close()
		go func() { time.Sleep(time.Second); c.Close() }()
		if _, err := c.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("read across a close: %v", err)
		}
	})
}

// A connection comes from the address it is dialed from, at both its ends.
func TestDialFrom(t *testing.T) {
	n := New()
	ln, err := n.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	src := netip.MustParseAddr("127.0.0.2")
	c, err := n.DialFrom(t.Context(), src, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if from := s.RemoteAddr().(*net.TCPAddr).AddrPort(); from.Addr() != src || c.LocalAddr().String() != from.String() {
		t.Fatalf("dialed from %v, accepted from %v", c.LocalAddr(), from)
	}
}

// A close ends writing before the read it wakes, so whoever that wakes has
// nothing more to say to the far side: with the writing half held, reading
// hasn't ended yet.
func TestCloseEndsWritingFirst(t *testing.T) {
	c, s := pair(t)
	defer c.Close()
	sc := s.(*conn)
	sc.w.mu.Lock()
	closed := make(chan struct{})
	go func() { s.Close(); close(closed) }()
	let := sync.OnceFunc(sc.w.mu.Unlock)
	defer let()
	testpark.Wait(t, closed, "sync.Mutex.Lock", "testmem.(*conn).Close(")
	sc.r.mu.Lock()
	gone := sc.r.rgone
	sc.r.mu.Unlock()
	if gone {
		t.Fatal("reading ended before writing")
	}
	let()
	<-closed
}

// failed is a testing.TB that notes a failure rather than having one.
type failed struct {
	testing.TB
	said string
}

func (f *failed) Helper() {}

func (f *failed) Fatalf(format string, args ...any) {
	f.said = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// CutAt passes a stream that came until the instant, and fails one cut
// before it or after it, one that had gone quiet, and one that ended.
func TestCutAt(t *testing.T) {
	const every = 20 * time.Millisecond
	broken := errors.New("broken")
	for _, c := range []struct {
		name       string
		quiet, end time.Duration
		err        error
		want       string // in the failure; "" for none
	}{
		{"at the instant", 100 * time.Millisecond, 110 * time.Millisecond, broken, ""},
		{"before it", 100 * time.Millisecond, 105 * time.Millisecond, broken, "cut -5ms from"},
		{"after it", 200 * time.Millisecond, 115 * time.Millisecond, broken, "cut 5ms from"},
		{"quiet", 40 * time.Millisecond, 110 * time.Millisecond, broken, "nothing for 70ms"},
		{"cleanly", 100 * time.Millisecond, 110 * time.Millisecond, io.EOF, "ended cleanly"},
	} {
		t.Run(c.name, func(t *testing.T) {
			Bubble(t, func(t *testing.T) {
				start := time.Now()
				r, w := io.Pipe()
				time.AfterFunc(c.end, func() { w.CloseWithError(c.err) })
				var wg sync.WaitGroup
				defer wg.Wait()
				wg.Go(func() {
					for d := time.Duration(0); d <= c.quiet; d += every {
						time.Sleep(time.Until(start.Add(d)))
						if _, err := io.WriteString(w, "x\n"); err != nil {
							return
						}
					}
				})
				s, f := Follow(r), &failed{TB: t}
				done := make(chan struct{})
				go func() {
					defer close(done)
					s.CutAt(f, start.Add(110*time.Millisecond), every, "it")
				}()
				<-done
				if c.want == "" && f.said != "" || !strings.Contains(f.said, c.want) {
					t.Fatalf("said %q, want %q", f.said, c.want)
				}
			})
		})
	}
}
