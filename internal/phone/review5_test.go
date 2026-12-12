package phone

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/peer"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
)

// The peer listener's lease review, where the phone listener shares the
// arithmetic (docs/phone.md, "Review fixes", W1–W3).

// goneWithin: c is closed by the server within d.
func goneWithin(t *testing.T, c net.Conn, d time.Duration, what string) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(d))
	for {
		_, err := c.Read(make([]byte, 64))
		if err == nil {
			continue
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatalf("%s: the socket is still open after %v", what, d)
		}
		return
	}
}

// leaseClock is a lease clock only the test moves; real time doesn't.
// jump moves the wall clock alone (a suspend forward, a step backward);
// awake moves both. Real timers still run on real time.
type leaseClock struct {
	base       time.Time
	wall, mono atomic.Int64
}

func newLeaseClock() *leaseClock { return &leaseClock{base: time.Now().Round(0)} }

func (c *leaseClock) clock() peer.Clock {
	return peer.Clock{
		Wall: func() time.Time { return c.base.Add(time.Duration(c.wall.Load())) },
		Mono: func() time.Duration { return time.Duration(c.mono.Load()) },
	}
}

func (c *leaseClock) jump(d time.Duration) { c.wall.Add(int64(d)) }

func (c *leaseClock) awake(d time.Duration) {
	c.wall.Add(int64(d))
	c.mono.Add(int64(d))
}

// waitRegistered: n connections registered, none pending.
func (h *harness) waitRegistered(n int) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if p, c := h.counts(); p == 0 && c == n {
			return
		}
		if time.Now().After(deadline) {
			p, c := h.counts()
			h.t.Fatalf("%d pending and %d registered, want %d registered", p, c, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// W1: a wall clock stepped back doesn't stretch a lease: once the awake
// monotonic clock passes it, a request is refused while the lease's real
// timer is still pending, and the sweep closes the connection.
func TestPhoneBackwardStep(t *testing.T) {
	h := newHarness(t, nil)
	clk := newLeaseClock()
	h.s.clock = clk.clock()
	h.s.lease = 10 * time.Second // the real timer won't fire in the test
	h.s.renewBelow = time.Nanosecond
	h.s.sweep = time.Hour
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	c := h.client(false)
	if resp, _ := do(t, c, req("GET", "/", "", session, nav)); resp.StatusCode != 200 {
		t.Fatalf("before the step: %d", resp.StatusCode)
	}
	h.waitRegistered(1)
	clk.jump(-time.Hour)
	clk.awake(9 * time.Second)
	if resp, _ := do(t, c, req("GET", "/", "", session, nav)); resp.StatusCode != 200 {
		t.Fatalf("refused with a second of awake time left: %d", resp.StatusCode)
	}
	clk.awake(2 * time.Second) // the wall clock still 49 minutes short of it
	if resp, err := c.Do(req("GET", "/", "", session, nav)); err == nil {
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Fatal("a lease stretched by a backward step admitted a request")
		}
	}
	h.s.sweepOnce()
	h.waitRegistered(0)
}

// W2, X2: a suspend while the accept's whois is asked comes out of the
// lease: one that lapsed meanwhile gets no TLS; the next connection does.
func TestPhoneSuspendDuringAdmission(t *testing.T) {
	h := newHarness(t, nil)
	var clk jumpClock
	h.s.now, h.s.clock = clk.now, clk.lease()
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	var jumped atomic.Bool
	h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		if !jumped.Swap(true) {
			clk.jump(2 * time.Hour)
		}
		return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
	})
	if tc, err := h.dialTLS(); err == nil {
		tc.Close()
		t.Fatal("TLS started on a whois answer from before a sleep")
	}
	if _, c := h.counts(); c != 0 {
		t.Fatalf("%d registered", c)
	}
	tc, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	h.waitRegistered(1)
}

// W2: a renewed lease runs from before the whois that granted it.
func TestPhoneRenewalRunsFromAsking(t *testing.T) {
	h := newHarness(t, nil)
	clk := newLeaseClock()
	h.s.clock = clk.clock()
	h.s.lease = 10 * time.Second
	h.s.renewBelow = 20 * time.Second
	h.s.sweep = time.Hour
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	tc, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	h.waitRegistered(1)
	clk.awake(5 * time.Second)
	asked := h.s.clock.Now()
	h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		clk.jump(3 * time.Second) // asleep 3s while asked
		return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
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

// W3: the sweep closes lapsed connections in its scan, so none waits
// behind a renewal whose whois has stalled.
func TestPhoneSweepClosesLapsed(t *testing.T) {
	h := newHarness(t, nil)
	clk := newLeaseClock()
	h.s.clock = clk.clock()
	h.s.lease = 10 * time.Second
	h.s.renewBelow = 8 * time.Second
	h.s.sweep = time.Hour // sweepOnce by hand
	h.s.maxRenewals = 1
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	var old []net.Conn
	for range 3 {
		tc, err := h.dialTLS()
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
		old = append(old, tc)
	}
	h.waitRegistered(3)
	clk.awake(6 * time.Second)
	fresh, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	h.waitRegistered(4)
	clk.awake(5 * time.Second) // the three lapsed; the fresh one due
	release := make(chan struct{})
	var asked atomic.Int32
	h.api.SetWhois(func(ctx context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		asked.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
	})
	done := make(chan struct{})
	go func() { h.s.sweepOnce(); close(done) }()
	for _, tc := range old {
		goneWithin(t, tc, time.Second, "a lapsed lease behind a stalled renewal")
	}
	close(release)
	<-done
	if n := asked.Load(); n != 1 {
		t.Fatalf("whois asked %d times; only the fresh lease was due", n)
	}
}

// X3: a renewal queued behind another's whois, its lease lapsed while it
// waited, closes its connection without asking whois.
func TestPhoneRenewalLapsedWhileQueued(t *testing.T) {
	h := newHarness(t, nil)
	clk := newLeaseClock()
	h.s.clock = clk.clock()
	h.s.lease = 10 * time.Second
	h.s.renewBelow = 20 * time.Second // both due at once
	h.s.sweep = time.Hour
	h.s.maxRenewals = 1 // one at a time: the second waits on the first
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	for range 2 {
		tc, err := h.dialTLS()
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
	}
	h.waitRegistered(2)
	var asked atomic.Int32
	h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		if asked.Add(1) == 1 {
			clk.jump(2 * time.Hour) // asleep during the first renewal's whois
		}
		return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
	})
	h.s.sweepOnce()
	if n := asked.Load(); n != 1 {
		t.Fatalf("whois asked %d times; the queued renewal's lease had lapsed", n)
	}
	h.waitRegistered(0)
}
