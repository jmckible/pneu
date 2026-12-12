package peer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/tailscale"
)

// testClock is a Clock only the test moves; real time doesn't. jump
// moves the wall clock alone: forward, as a suspend does (the monotonic
// clock stopped meanwhile), or backward, as a step does. awake moves
// both, as time awake does. Real timers still run on real time.
type testClock struct {
	base       time.Time
	wall, mono atomic.Int64
}

func newTestClock() *testClock { return &testClock{base: time.Now().Round(0)} }

func (c *testClock) clock() Clock {
	return Clock{
		Wall: func() time.Time { return c.base.Add(time.Duration(c.wall.Load())) },
		Mono: func() time.Duration { return time.Duration(c.mono.Load()) },
	}
}

func (c *testClock) jump(d time.Duration) { c.wall.Add(int64(d)) }

func (c *testClock) awake(d time.Duration) {
	c.wall.Add(int64(d))
	c.mono.Add(int64(d))
}

// A lease that lapsed across a jump of the wall clock refuses Identify,
// though its timer (monotonic) hasn't fired and no sweep has run.
func TestLeaseLapsedAcrossJump(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	h := newHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.sweep = time.Hour // no sweep: Identify alone decides
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	resp, _, err := get(t, h.client(&mac, nil), h.url("/"))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("before the jump: %v", err)
	}
	sh.mu.Lock()
	r := sh.lastReq
	sh.mu.Unlock()
	if _, _, ok := h.s.Identify(r); !ok {
		t.Fatal("refused before the jump")
	}
	clk.jump(2 * time.Hour)
	if _, _, ok := h.s.Identify(r); ok {
		t.Fatal("a lease from before the jump admitted a request")
	}
}

// A renewal whose whois answers yes after the lease ran out (the machine
// slept while it was asked) closes the connection, never extends it.
func TestRenewalAfterJumpCloses(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	h := newHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = 10 * time.Second
		s.renewBelow = 20 * time.Second // every sweep renews
		s.sweep = 50 * time.Millisecond
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	sse := open(t, h.client(&mac, nil), h.url("/sse"))
	defer sse.Close()
	var jumped atomic.Bool
	h.api.setWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		if !jumped.Swap(true) {
			clk.jump(2 * time.Hour)
		}
		return goodWhoIs(a.Addr()), nil
	})
	if err := drainErr(sse, 3*time.Second); err == nil || err == io.EOF {
		t.Fatalf("stream after a renewal answered past the lease: %v", err)
	}
	waitFor(t, "the connection finished", 2*time.Second, func() bool { return h.registered() == 0 })
}

// Woke closes a live connection with its streams, and a handshake whose
// whois came before it doesn't register; the client's next dial does.
func TestWoke(t *testing.T) {
	t.Run("live", func(t *testing.T) {
		sh := newStreamHandler()
		h := newHarness(t, sh.build, nil)
		mac := newIdentity(t)
		h.pair("macbook", clientNode, mac)
		c := h.client(&mac, nil)
		sse := open(t, c, h.url("/sse"))
		defer sse.Close()
		h.s.Woke()
		if err := drainErr(sse, 2*time.Second); err == nil || err == io.EOF {
			t.Fatalf("stream after a wake: %v", err)
		}
		waitFor(t, "the connection finished", 2*time.Second, func() bool { return h.registered() == 0 })
		if resp, body, err := get(t, h.client(&mac, nil), h.url("/")); err != nil || resp.StatusCode != 200 || body != "ok" {
			t.Fatalf("redial after the wake: %v %q", err, body)
		}
	})
	t.Run("handshaking", func(t *testing.T) {
		var h *harness
		var woke atomic.Bool
		h = newHarness(t, okHandler, func(s *Server) {
			s.beforeRegister = func() {
				if woke.CompareAndSwap(false, true) {
					h.s.Woke() // between the handshake's whois and its registration
				}
			}
		})
		mac := newIdentity(t)
		h.pair("macbook", clientNode, mac)
		if _, _, err := get(t, h.client(&mac, nil), h.url("/")); err == nil {
			t.Fatal("a handshake whose whois came before the wake registered")
		}
		if !woke.Load() || h.registered() != 0 {
			t.Fatalf("woke %v, %d registered", woke.Load(), h.registered())
		}
		if resp, body, err := get(t, h.client(&mac, nil), h.url("/")); err != nil || resp.StatusCode != 200 {
			t.Fatalf("redial after the wake: %v %q", err, body)
		}
	})
}

// A removal pending across a wake still acknowledges only once the
// removed peer's handlers have returned, and then does.
func TestRemovalAcrossWake(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	h := newHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := s.Identify(r); !ok {
				http.Error(w, "refused", http.StatusForbidden)
				return
			}
			entered <- struct{}{}
			<-release // a write that outlives its request's cancellation
			io.WriteString(w, "ok")
		})
	}, func(s *Server) { s.closeWait = 3 * time.Second })
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	go func() {
		if resp, err := h.client(&mac, nil).Get(h.url("/hold")); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	acked := make(chan error, 1)
	go func() { acked <- h.unpair("macbook") }()
	time.Sleep(50 * time.Millisecond) // the removal is waiting on the handler
	h.s.Woke()
	select {
	case err := <-acked:
		t.Fatalf("the removal acknowledged with a handler running (%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-acked:
		if err != nil {
			t.Fatalf("removal: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the removal hung after its handler returned")
	}
}

// The sweep closes a connection whose lease ran out on the wall clock,
// though its timer (monotonic) is far from firing and whois doesn't
// answer.
func TestSweepClosesLapsed(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	h := newHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = 10 * time.Second
		s.renewBelow = time.Millisecond // no renewal before the jump
		s.sweep = 50 * time.Millisecond
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	sse := open(t, h.client(&mac, nil), h.url("/sse"))
	defer sse.Close()
	h.api.setWhois(func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
		return tailscale.WhoIs{}, errors.New("tailscaled: connection refused")
	})
	clk.jump(2 * time.Hour)
	if err := drainErr(sse, 2*time.Second); err == nil || err == io.EOF {
		t.Fatalf("stream after its lease lapsed across a jump: %v", err)
	}
}

// W1: a wall clock stepped back doesn't stretch a lease: once the awake
// monotonic clock passes it, Identify refuses while the lease's real
// timer is still pending, and the sweep closes the connection.
func TestBackwardStep(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	h := newHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = 10 * time.Second     // the real timer won't fire in the test
		s.renewBelow = time.Nanosecond // never due before it lapses
		s.sweep = time.Hour            // sweepOnce by hand
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	c := h.client(&mac, nil)
	if resp, _, err := get(t, c, h.url("/")); err != nil || resp.StatusCode != 200 {
		t.Fatalf("before the step: %v", err)
	}
	sh.mu.Lock()
	r := sh.lastReq
	sh.mu.Unlock()
	sse := open(t, c, h.url("/sse"))
	defer sse.Close()
	clk.jump(-time.Hour)
	clk.awake(9 * time.Second)
	if _, _, ok := h.s.Identify(r); !ok {
		t.Fatal("refused with a second of awake time left")
	}
	clk.awake(2 * time.Second) // the wall clock still 49 minutes short of it
	if _, _, ok := h.s.Identify(r); ok {
		t.Fatal("a lease stretched by a backward step admitted a request")
	}
	h.s.sweepOnce()
	if err := drainErr(sse, 2*time.Second); err == nil || err == io.EOF {
		t.Fatalf("stream after its lease's awake time: %v", err)
	}
}

// W2: a suspend while admission's whois is asked comes out of the lease:
// one that lapsed meanwhile doesn't register.
func TestSuspendDuringAdmission(t *testing.T) {
	clk := newTestClock()
	h := newHarness(t, okHandler, func(s *Server) { s.clock = clk.clock() })
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	var jumped atomic.Bool
	h.api.setWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		if !jumped.Swap(true) {
			clk.jump(2 * time.Hour) // asleep while whois was asked
		}
		return goodWhoIs(a.Addr()), nil
	})
	if _, _, err := get(t, h.client(&mac, nil), h.url("/")); err == nil {
		t.Fatal("a lease granted before a sleep registered after it")
	}
	if h.registered() != 0 {
		t.Fatalf("%d registered", h.registered())
	}
	if resp, _, err := get(t, h.client(&mac, nil), h.url("/")); err != nil || resp.StatusCode != 200 {
		t.Fatalf("the next dial: %v", err)
	}
}

// W2: a renewed lease runs from before the whois that granted it, not
// from its answer.
func TestRenewalRunsFromAsking(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	h := newHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = 10 * time.Second
		s.renewBelow = 20 * time.Second // due at once
		s.sweep = time.Hour             // sweepOnce by hand
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	sse := open(t, h.client(&mac, nil), h.url("/sse"))
	defer sse.Close()
	clk.awake(5 * time.Second)
	asked := h.s.clock.Now()
	h.api.setWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		clk.jump(3 * time.Second) // asleep 3s while asked
		return goodWhoIs(a.Addr()), nil
	})
	h.s.sweepOnce()
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	if len(h.s.conns) != 1 {
		t.Fatalf("%d connections", len(h.s.conns))
	}
	for c := range h.s.conns {
		if c.revoked {
			t.Fatal("renewal closed a lease with time left")
		}
		if want := asked.Add(10 * time.Second); c.lease != want {
			t.Fatalf("renewed lease %+v, want %+v: from before the whois that granted it", c.lease, want)
		}
	}
}

// W3: the sweep's scan closes a lapsed connection at once, without
// starting a renewal or waiting on a whois it doesn't need.
func TestSweepClosesLapsedWithoutWhois(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	release := make(chan struct{})
	defer close(release)
	var renewals atomic.Int32
	h := newHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = 10 * time.Second
		s.renewBelow = time.Nanosecond
		s.sweep = 50 * time.Millisecond
		s.beforeRenew = func() { // a renewal that never gets going
			renewals.Add(1)
			<-release
		}
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	sse := open(t, h.client(&mac, nil), h.url("/sse"))
	defer sse.Close()
	var asked atomic.Int32
	h.api.setWhois(func(ctx context.Context, _ netip.AddrPort) (tailscale.WhoIs, error) {
		asked.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return tailscale.WhoIs{}, errors.New("tailscaled: no answer")
	})
	clk.jump(2 * time.Hour)
	if err := drainErr(sse, time.Second); err == nil || err == io.EOF {
		t.Fatalf("stream on a lapsed lease kept going while whois hung: %v", err)
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("whois asked %d times for a lapsed lease", n)
	}
	if n := renewals.Load(); n != 0 {
		t.Fatalf("%d renewals started for a lapsed lease: the scan closes it", n)
	}
}

// X3: a renewal whose connection lapsed after the sweep's scan closes it
// without asking whois.
func TestRenewalLapsedBeforeAsking(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	var once atomic.Bool
	h := newHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = 10 * time.Second
		s.renewBelow = 20 * time.Second // due at once
		s.sweep = time.Hour             // sweepOnce by hand
		s.beforeRenew = func() {
			if !once.Swap(true) {
				clk.jump(2 * time.Hour) // asleep between the scan and the renewal
			}
		}
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	sse := open(t, h.client(&mac, nil), h.url("/sse"))
	defer sse.Close()
	var asked atomic.Int32
	h.api.setWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		asked.Add(1)
		return goodWhoIs(a.Addr()), nil
	})
	h.s.sweepOnce()
	if n := asked.Load(); n != 0 {
		t.Fatalf("whois asked %d times for a lapsed lease", n)
	}
	if err := drainErr(sse, 2*time.Second); err == nil || err == io.EOF {
		t.Fatalf("stream on a lapsed lease: %v", err)
	}
}

// W5: the other order. A wake first, its connection's handler still
// running; then a removal: it acknowledges only once that handler has
// returned.
func TestWakeThenRemoval(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	h := newHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := s.Identify(r); !ok {
				http.Error(w, "refused", http.StatusForbidden)
				return
			}
			entered <- struct{}{}
			<-release
			io.WriteString(w, "ok")
		})
	}, func(s *Server) { s.closeWait = 3 * time.Second })
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	go func() {
		if resp, err := h.client(&mac, nil).Get(h.url("/hold")); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	h.s.Woke()
	acked := make(chan error, 1)
	go func() { acked <- h.unpair("macbook") }()
	select {
	case err := <-acked:
		t.Fatalf("the removal acknowledged with a handler running (%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-acked:
		if err != nil {
			t.Fatalf("removal: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the removal hung after its handler returned")
	}
}
