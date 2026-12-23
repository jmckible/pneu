package peer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/testmem"
)

// testClock is a Clock only the test moves; real time doesn't. jump
// moves the wall clock alone: forward, as a suspend does (the monotonic
// clock stopped meanwhile), or backward, as a step does. awake moves
// both, as time awake does. Timers run on real time, or a bubble's.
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
// slept while it was asked) closes the connection, never extends it: not
// even when the lease that answer grants, which runs from the asking, has
// time left.
func TestRenewalAfterJumpCloses(t *testing.T) {
	for name, slept := range map[string]time.Duration{
		"past the old lease alone": 15 * time.Second, // at 65s; the renewed one would run to 110s
		"past the renewed one too": 2 * time.Hour,
	} {
		t.Run(name, func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				sh := newStreamHandler()
				clk := newTestClock()
				h := memHarness(t, sh.build, func(s *Server) {
					s.clock = clk.clock()
					s.lease = time.Minute
					s.renewBelow = 20 * time.Second
					s.sweep = time.Hour // sweepOnce by hand
				})
				mac := newIdentity(t)
				h.pair("macbook", clientNode, mac)
				sse := follow(t, h.client(&mac, nil), h.url("/sse"))
				time.Sleep(aWhile)
				clk.awake(50 * time.Second)
				var asked atomic.Int32
				h.api.setWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
					asked.Add(1)
					clk.jump(slept)
					return goodWhoIs(a.Addr()), nil
				})
				at := time.Now()
				h.s.sweepOnce()
				if n := asked.Load(); n != 1 {
					t.Fatalf("whois asked %d times", n)
				}
				if n := h.live(); n != 0 {
					t.Fatal("a renewal answered after the lease ran out extended it")
				}
				closedAt(t, h.last(), at, "after a renewal answered past the lease")
				sse.CutAt(t, at, tick, "after a renewal answered past the lease")
				h.noneLeft(at, "after a renewal answered past the lease")
			})
		})
	}
}

// Woke closes a live connection with its streams, and a handshake whose
// whois came before it doesn't register; the client's next dial does.
func TestWoke(t *testing.T) {
	t.Run("live", func(t *testing.T) { testmem.Bubble(t, testWokeLive) })
	t.Run("handshaking", testWokeHandshaking)
}

func testWokeLive(t *testing.T) {
	sh := newStreamHandler()
	h := memHarness(t, sh.build, nil)
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	c := h.client(&mac, nil)
	sse := follow(t, c, h.url("/sse"))
	time.Sleep(aWhile)
	conn, at := h.last(), time.Now()
	h.s.Woke()
	closedAt(t, conn, at, "after a wake")
	sse.CutAt(t, at, tick, "after a wake")
	h.noneLeft(at, "after a wake")
	if resp, body, err := get(t, h.client(&mac, nil), h.url("/")); err != nil || resp.StatusCode != 200 || body != "ok" {
		t.Fatalf("redial after the wake: %v %q", err, body)
	}
}

func testWokeHandshaking(t *testing.T) {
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
}

// A removal pending across a wake still acknowledges only once the
// removed peer's handlers have returned, and then does.
func TestRemovalAcrossWake(t *testing.T) { testmem.Bubble(t, testRemovalAcrossWake) }

func testRemovalAcrossWake(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	defer let() // or a failure leaves the handler for good, and the bubble with it
	h := memHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := s.Identify(r); !ok {
				http.Error(w, "refused", http.StatusForbidden)
				return
			}
			entered <- struct{}{}
			<-release // a write that outlives its request's cancellation
			io.WriteString(w, "ok")
		})
	}, func(s *Server) { s.closeWait = hang })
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
	unanswered(t, acked, "while the removed peer's handler ran")
	if h.paired("macbook") {
		t.Fatal("the removal hasn't been applied: the wake would come first")
	}
	h.s.Woke()
	unanswered(t, acked, "on the wake, with the handler still running")
	at := time.Now()
	let()
	answered(t, acked, at)
}

// The sweep closes a connection whose lease ran out on the wall clock,
// though its timer (monotonic) is far from firing and whois doesn't
// answer.
func TestSweepClosesLapsed(t *testing.T) { testmem.Bubble(t, testSweepClosesLapsed) }

func testSweepClosesLapsed(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	h := memHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = time.Hour
		s.renewBelow = time.Millisecond // no renewal before the jump
		s.sweep = 50 * time.Millisecond
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	sse := follow(t, h.client(&mac, nil), h.url("/sse"))
	h.api.setWhois(func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
		return tailscale.WhoIs{}, errors.New("tailscaled: connection refused")
	})
	conn, next := h.last(), h.nextTick(h.s.sweep)
	clk.jump(2 * time.Hour)
	closedAt(t, conn, next, "after its lease lapsed across a jump")
	sse.CutAt(t, next, tick, "after its lease lapsed across a jump")
}

// W1: a wall clock stepped back doesn't stretch a lease: once the awake
// monotonic clock passes it, Identify refuses while the lease's real
// timer is still pending, and the sweep closes the connection.
func TestBackwardStep(t *testing.T) { testmem.Bubble(t, testBackwardStep) }

func testBackwardStep(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	h := memHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = 10 * time.Minute     // the real timer won't fire in the test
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
	sse := follow(t, c, h.url("/sse"))
	time.Sleep(aWhile)
	clk.jump(-time.Hour)
	clk.awake(9 * time.Minute)
	if _, _, ok := h.s.Identify(r); !ok {
		t.Fatal("refused with a minute of awake time left")
	}
	clk.awake(2 * time.Minute) // the wall clock still an hour short of it
	if _, _, ok := h.s.Identify(r); ok {
		t.Fatal("a lease stretched by a backward step admitted a request")
	}
	at := time.Now()
	h.s.sweepOnce()
	closedAt(t, h.last(), at, "after its lease's awake time")
	sse.CutAt(t, at, tick, "after its lease's awake time")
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
	testmem.Bubble(t, testSweepClosesLapsedWithoutWhois)
}

func testSweepClosesLapsedWithoutWhois(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	release := make(chan struct{})
	defer close(release)
	var renewals atomic.Int32
	h := memHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = time.Hour
		s.renewBelow = time.Nanosecond
		s.sweep = 50 * time.Millisecond
		s.beforeRenew = func() { // a renewal that never gets going
			renewals.Add(1)
			<-release
		}
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	sse := follow(t, h.client(&mac, nil), h.url("/sse"))
	var asked atomic.Int32
	h.api.setWhois(func(ctx context.Context, _ netip.AddrPort) (tailscale.WhoIs, error) {
		asked.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return tailscale.WhoIs{}, errors.New("tailscaled: no answer")
	})
	conn, next := h.last(), h.nextTick(h.s.sweep)
	clk.jump(2 * time.Hour)
	closedAt(t, conn, next, "on a lapsed lease while whois hung")
	sse.CutAt(t, next, tick, "on a lapsed lease while whois hung")
	if n := asked.Load(); n != 0 {
		t.Fatalf("whois asked %d times for a lapsed lease", n)
	}
	if n := renewals.Load(); n != 0 {
		t.Fatalf("%d renewals started for a lapsed lease: the scan closes it", n)
	}
}

// X3: a renewal whose connection lapsed after the sweep's scan closes it
// without asking whois.
func TestRenewalLapsedBeforeAsking(t *testing.T) { testmem.Bubble(t, testRenewalLapsedBeforeAsking) }

func testRenewalLapsedBeforeAsking(t *testing.T) {
	sh := newStreamHandler()
	clk := newTestClock()
	var once atomic.Bool
	h := memHarness(t, sh.build, func(s *Server) {
		s.clock = clk.clock()
		s.lease = time.Hour
		s.renewBelow = 2 * time.Hour // due at once
		s.sweep = time.Hour          // sweepOnce by hand
		s.beforeRenew = func() {
			if !once.Swap(true) {
				clk.jump(2 * time.Hour) // asleep between the scan and the renewal
			}
		}
	})
	mac := newIdentity(t)
	h.pair("macbook", clientNode, mac)
	sse := follow(t, h.client(&mac, nil), h.url("/sse"))
	var asked atomic.Int32
	h.api.setWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		asked.Add(1)
		return goodWhoIs(a.Addr()), nil
	})
	time.Sleep(aWhile)
	at := time.Now()
	h.s.sweepOnce()
	if n := asked.Load(); n != 0 {
		t.Fatalf("whois asked %d times for a lapsed lease", n)
	}
	closedAt(t, h.last(), at, "on a lapsed lease")
	sse.CutAt(t, at, tick, "on a lapsed lease")
}

// W5: the other order. A wake first, its connection's handler still
// running; then a removal: it acknowledges only once that handler has
// returned.
func TestWakeThenRemoval(t *testing.T) { testmem.Bubble(t, testWakeThenRemoval) }

func testWakeThenRemoval(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	defer let() // or a failure leaves the handler for good, and the bubble with it
	h := memHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := s.Identify(r); !ok {
				http.Error(w, "refused", http.StatusForbidden)
				return
			}
			entered <- struct{}{}
			<-release
			io.WriteString(w, "ok")
		})
	}, func(s *Server) { s.closeWait = hang })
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
	unanswered(t, acked, "while the handler ran")
	if h.paired("macbook") {
		t.Fatal("the removal hasn't been applied: nothing has waited for the handler")
	}
	at := time.Now()
	let()
	answered(t, acked, at)
}
