package testport

import (
	"errors"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// A claimed port can be bound on both loopbacks, and claimed by no one
// else until its test ends.
func TestPort(t *testing.T) {
	var port int
	t.Run("held", func(t *testing.T) {
		port = Port(t)
		if ln, err := take(port); !errors.Is(err, syscall.EADDRINUSE) {
			if err == nil {
				ln.Close()
			}
			t.Fatalf("a second claim of %d: %v", port, err)
		}
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			t.Fatal(err)
		}
		ln.Close()
	})
	ln, err := take(port)
	if err != nil {
		t.Fatalf("after the test that held it: %v", err)
	}
	ln.Close()
}

// A port something listens on, or whose last connection is still closing,
// is not given out.
func TestTakeInUse(t *testing.T) {
	port := Port(t)
	// Port holds the claim, so ask what take asks after it.
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	if err := free("127.0.0.1", port); !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("with a listener: %v", err)
	}
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	server.Close() // first, so TIME_WAIT is on this port
	client.SetReadDeadline(time.Now().Add(10 * time.Second))
	client.Read(make([]byte, 1)) // its FIN has arrived
	client.Close()
	if err := free("127.0.0.1", port); !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("with a connection closing: %v", err)
	}
}
