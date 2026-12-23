// Package testport gives a test a TCP port of its own on both loopbacks,
// for the code that must be told a port number: a child process that binds
// it itself, or a listener whose rebinding is what's tested. A test that
// can hold its listener asks for 127.0.0.1:0 instead.
package testport

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"strconv"
	"syscall"
	"testing"
)

// Port is a port nothing listens on, on 127.0.0.1 or ::1, nor has a
// connection still closing on. It is this test's until it ends, whatever
// other tests run beside it, in this process, another package's or another
// checkout's.
//
// Asking for port 0, closing and binding the number again leaves a window
// in which the kernel hands it to anyone. Here the claim is a listener on
// the same port of 127.0.0.2, held for the test: one holder at a time, and
// no conflict with a bind of 127.0.0.1 or ::1. The port is outside the
// range the kernel picks from, so no port 0 or outgoing connection takes it.
func Port(t testing.TB) int {
	t.Helper()
	lo, hi := span()
	n := hi - lo
	first := rand.IntN(n)
	for i := range n {
		port := lo + (first+i)%n
		claim, err := take(port)
		if errors.Is(err, syscall.EADDRINUSE) {
			continue
		}
		if err != nil {
			t.Fatalf("claiming port %d: %v", port, err)
		}
		t.Cleanup(func() { claim.Close() })
		return port
	}
	t.Fatalf("no port free on both loopbacks in %d-%d", lo, hi-1)
	return 0
}

// take claims port, or fails with EADDRINUSE when another test has it or
// something is on it.
func take(port int) (net.Listener, error) {
	claim, err := net.Listen("tcp", net.JoinHostPort("127.0.0.2", strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	for _, host := range []string{"127.0.0.1", "::1"} {
		err := free(host, port)
		if host == "::1" && (errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT)) {
			continue // no IPv6 loopback here
		}
		if err != nil {
			claim.Close()
			return nil, err
		}
	}
	return claim, nil
}

// free binds without SO_REUSEADDR, as lieer does, so a connection in
// TIME_WAIT counts as in use.
func free(host string, port int) error {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0)
		}); err != nil {
			return err
		}
		return serr
	}}
	ln, err := lc.Listen(context.Background(), "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return ln.Close()
}

// span is the ports to pick from, lo up to but not including hi: those
// below the kernel's own range, or a fixed stretch when that range leaves
// too few.
func span() (lo, hi int) {
	lo, hi = 10000, 32768
	if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range"); err == nil {
		var low int
		if _, err := fmt.Sscan(string(b), &low); err == nil && low >= lo+1000 {
			hi = min(low, 65536)
		}
	}
	return lo, hi
}
