package testmem

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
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
