package phone

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/testpark"
	"github.com/jmckible/pneu/internal/web"
)

// The final review's findings (docs/phone.md, "Review fixes", V1–V6).

// V1: whois answers yes, but the lease ran out (the machine slept) while
// it was asked: the connection is closed, never renewed, not even when the
// lease that answer grants, which runs from the asking, has time left.
func TestRenewalAfterLapse(t *testing.T) {
	for name, slept := range map[string]time.Duration{
		"past the old lease alone": 15 * time.Second, // at 65s; the renewed one would run to 110s
		"past the renewed one too": 2 * time.Hour,
	} {
		t.Run(name, func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				h := memHarness(t, nil)
				clk := newLeaseClock()
				h.s.clock = clk.clock()
				h.s.lease, h.s.renewBelow = time.Minute, 20*time.Second
				h.s.sweep = time.Hour // sweepOnce by hand
				h.start()
				h.pairPhone("iphone", token)
				h.waitState(control.PhoneListening)
				tc, err := h.dialTLS()
				if err != nil {
					t.Fatal(err)
				}
				defer tc.Close()
				h.waitRegistered(1)
				clk.awake(50 * time.Second)
				var asked atomic.Int32
				h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
					asked.Add(1)
					clk.jump(slept)
					return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
				})
				at := time.Now()
				h.s.sweepOnce()
				if n := asked.Load(); n != 1 {
					t.Fatalf("whois asked %d times", n)
				}
				goneAt(t, tc, h.last(), at, "after a renewal answered past the lease")
				h.noneLeft(at, "after a renewal answered past the lease")
			})
		})
	}
}

// confirmed runs a pairing up to a confirmed number and returns the
// session hash and the attempt's secret (the phone's Continue).
func confirmed(t *testing.T, h *harness) (string, string) {
	t.Helper()
	code, _ := NewCode()
	snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
	e := h.s.EnterCode(id, code)
	if e.Outcome != web.PairRight {
		t.Fatalf("%+v", e)
	}
	c, err := h.s.Confirm("iphone", e.Number)
	if err != nil {
		t.Fatal(err)
	}
	return c.Session, e.Attempt
}

func pairedID(session string) web.PhoneID {
	return web.PhoneID{Name: "iphone", Node: phoneNode, Paired: true, Session: session}
}

func writePaired(h *harness, session string) Snapshot {
	return h.update(func(f *File) error {
		r := f.Lookup("iphone")
		r.State, r.Code, r.Expires, r.Session = Paired, "", time.Time{}, session
		return nil
	})
}

// V2: a wake between the confirmed number and the reload that takes the
// paired record: the reload says that pairing was interrupted (the
// generation is live), and every later reload of it within AttemptTTL of
// the wake says so too (TestAttemptForgotten: not after).
func TestWakeInterruptsPairing(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	session, secret := confirmed(t, h)
	h.s.Woke(time.Hour)
	snap := writePaired(h, session)
	for range 2 {
		var ie *control.InterruptedError
		if err := h.s.Reload(snap.Generation, snap.Hash); !errors.As(err, &ie) || len(ie.Names) != 1 || ie.Names[0] != "iphone" {
			t.Fatalf("reload after the wake: %v", err)
		}
	}
	h.s.mu.Lock()
	gen := h.s.file.Generation
	h.s.mu.Unlock()
	if gen != snap.Generation {
		t.Fatalf("generation %d live, want %d", gen, snap.Generation)
	}
	if c := h.s.Continue(pairedID(session), secret); c.Outcome != web.ContinueGone {
		t.Fatalf("continue: %+v", c.Outcome)
	}
	// Removed: nothing to report any more.
	snap = h.update(func(f *File) error {
		f.Phones = nil
		return nil
	})
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil {
		t.Fatal(err)
	}
}

// V2: without a wake, the same reload is acknowledged.
func TestPairingNotInterrupted(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	session, secret := confirmed(t, h)
	snap := writePaired(h, session)
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil {
		t.Fatal(err)
	}
	if c := h.s.Continue(pairedID(session), secret); c.Outcome != web.ContinueSet {
		t.Fatalf("continue: %+v", c.Outcome)
	}
}

// V3: a wake's ended counts whose write failed are written on the sweep,
// so a restart before the code's ten minutes are up still finds it over.
func TestWakeWriteRetried(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	code, _ := NewCode()
	snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
	h.s.pmu.Lock()
	h.s.writeFile = func(string, []byte) error { return errors.New("disk full") }
	h.s.pmu.Unlock()
	h.s.Woke(time.Hour)
	h.s.pmu.Lock()
	h.s.writeFile = writeAtomic
	h.s.pmu.Unlock()
	h.s.sweepOnce()
	h.s.Close()
	s := restartOn(h)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	h.s = s
	if e := s.EnterCode(id, code); e.Outcome != web.PairEnded {
		t.Fatalf("after the restart: %+v", e)
	}
}

// V4: a reload stalled while holding mu: Close signals first, so control
// calls answer "shutting down" at once, and Close returns ErrCloseTimeout
// all the same, keeping daemon.lock. When it and they return is
// TestCloseBoundBehindMu's: here Close's own work, and a reset, wait on mu.
func TestCloseBehindStalledReload(t *testing.T) {
	h := newHarness(t, nil)
	h.s.joinWait = 300 * time.Millisecond
	var armed atomic.Bool
	entered := make(chan struct{}, 1)
	stall := make(chan struct{})
	h.s.inject = func(where string) {
		if where == "apply" && armed.Load() {
			entered <- struct{}{}
			<-stall
		}
	}
	h.start()
	// Released at the end: the stalled reload and the reset behind it
	// finish, writes and all, and Close's work goes on to the fences.
	t.Cleanup(func() {
		close(stall)
		finish(t, h.s)
		h.s.pmu.Lock()
		defer h.s.pmu.Unlock()
		h.s.rmu.Lock()
		defer h.s.rmu.Unlock()
		if !h.s.ledgerOff || !h.s.roff {
			t.Errorf("after the stall: pairing file fenced %v, resets.json %v", h.s.ledgerOff, h.s.roff)
		}
	})
	h.pairPhone("iphone", token)
	snap := h.update(func(f *File) error { return nil })
	armed.Store(true)
	reloaded := make(chan error, 1)
	go func() { reloaded <- h.s.Reload(snap.Generation, snap.Hash) }()
	<-entered // the reload holds mu
	// A reset admitted before Close waits behind it, to write resets.json
	// once it is let go.
	reset := make(chan error, 1)
	go func() { reset <- h.s.Reset("iphone") }()
	testpark.Wait(t, reset, "sync.Mutex.Lock", "phone.(*Server).reset(")
	closed := make(chan error, 1)
	go func() { closed <- h.s.Close() }()
	<-h.s.ctx.Done() // Close has begun
	for _, call := range []func() error{
		func() error { return h.s.Reset("iphone") },
		func() error { _, err := h.s.Confirm("iphone", "123456"); return err },
		func() error { return h.s.Reload(snap.Generation, snap.Hash) },
	} {
		done := make(chan error, 1)
		go func() { done <- call() }()
		select {
		case err := <-done:
			if !errors.Is(err, errClosing) {
				t.Fatalf("a control call while closing: %v", err)
			}
		case <-time.After(hang):
			t.Fatal("a control call waited on the stalled reload")
		}
	}
	for what, answer := range map[string]chan error{"reload": reloaded, "reset": reset} {
		select {
		case err := <-answer:
			if !errors.Is(err, errClosing) {
				t.Fatalf("the stalled %s: %v", what, err)
			}
		case <-time.After(hang):
			t.Fatalf("the stalled %s's caller waited on it", what)
		}
	}
	select {
	case err := <-closed:
		if !errors.Is(err, ErrCloseTimeout) {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(hang):
		t.Fatal("Close waited on the stalled reload")
	}
	if running, _ := h.store.DaemonRunning(); !running {
		t.Fatal("daemon.lock let go with the reload still stalled")
	}
}

// V4's bounds, exactly: with mu held by a stalled reload, nothing in Close
// takes longer than joinWait, and every control call, admitted before it or
// asked for after, answers the moment it begins. Close's work and the
// admitted reset are held at their first steps, as mu would hold them,
// because a goroutine waiting on a mutex stops a bubble's clock; so would
// anything else here that came to wait on mu.
func TestCloseBoundBehindMu(t *testing.T) {
	testmem.Bubble(t, func(t *testing.T) {
		h := memHarness(t, nil)
		h.s.joinWait = 300 * time.Millisecond
		h.s.sweep, h.s.reconcile = time.Hour, time.Hour // both take mu
		var armed atomic.Bool
		entered, stall := make(chan struct{}, 1), make(chan struct{})
		let := sync.OnceFunc(func() { close(stall) })
		h.s.inject = func(where string) {
			switch {
			case where == "close":
				<-stall
			case (where == "reset" || where == "apply") && armed.Load():
				entered <- struct{}{}
				<-stall
			}
		}
		h.start()
		defer let() // before start's cleanup, which waits for both
		h.pairPhone("iphone", token)
		h.waitState(control.PhoneListening)
		snap := h.update(func(f *File) error { return nil })
		synctest.Wait()
		armed.Store(true)
		reset := make(chan error, 1)
		go func() { reset <- h.s.Reset("iphone") }()
		<-entered // admitted, and stalled before it takes mu
		reloaded := make(chan error, 1)
		go func() { reloaded <- h.s.Reload(snap.Generation, snap.Hash) }()
		<-entered // the reload holds mu
		at := time.Now()
		closed := make(chan error, 1)
		go func() { closed <- h.s.Close() }()
		<-h.s.ctx.Done() // Close has begun
		for _, c := range []struct {
			what string
			call func() error
		}{
			{"the stalled reload", func() error { return <-reloaded }},
			{"the stalled reset", func() error { return <-reset }},
			{"a reset while closing", func() error { return h.s.Reset("iphone") }},
			{"a confirm while closing", func() error { _, err := h.s.Confirm("iphone", "123456"); return err }},
			{"a reload while closing", func() error { return h.s.Reload(snap.Generation, snap.Hash) }},
		} {
			if err := c.call(); !errors.Is(err, errClosing) || !time.Now().Equal(at) {
				t.Fatalf("%s answered after %v: %v", c.what, time.Since(at), err)
			}
		}
		if err := <-closed; !errors.Is(err, ErrCloseTimeout) || time.Since(at) != h.s.joinWait {
			t.Fatalf("Close after %v: %v", time.Since(at), err)
		}
		if running, _ := h.store.DaemonRunning(); !running {
			t.Fatal("daemon.lock let go with the reload still stalled")
		}
	})
}

// V5: a failed start leaves the Server off.
func TestOffAfterFailedStart(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.s.Close()
	if err := os.Chmod(h.store.path(PhonesFile), 0o644); err != nil {
		t.Fatal(err)
	}
	s := restartOn(h)
	if s.Off() {
		t.Fatal("off before starting")
	}
	if err := s.Start(); err == nil || !s.Off() {
		t.Fatalf("start %v, off %v", err, s.Off())
	}
}
