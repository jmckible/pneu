package phone

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
	"github.com/jmckible/pneu/internal/web"
)

// The final review's findings (docs/phone.md, "Review fixes", V1–V6).

// V1: whois answers yes, but the lease ran out (the machine slept) while
// it was asked: the connection is closed, never renewed.
func TestRenewalAfterLapse(t *testing.T) {
	h := newHarness(t, nil)
	var clk jumpClock
	h.s.now, h.s.clock = clk.now, clk.lease()
	h.s.renewBelow = 2 * h.s.lease // every sweep renews
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	tc, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	h.waitConns(1)
	var jumped atomic.Bool
	h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		if !jumped.Swap(true) {
			clk.jump(2 * time.Hour) // asleep while whois was asked
		}
		return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
	})
	waitGone(t, tc)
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
// within its bound, keeping daemon.lock.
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
	waitFor(t, "the reset to be admitted", func() bool { return running("phone.(*Server).reset(") })
	start := time.Now()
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
		case <-time.After(time.Second):
			t.Fatal("a control call waited on the stalled reload")
		}
	}
	for what, answer := range map[string]chan error{"reload": reloaded, "reset": reset} {
		select {
		case err := <-answer:
			if !errors.Is(err, errClosing) {
				t.Fatalf("the stalled %s: %v", what, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("the stalled %s's caller waited on it", what)
		}
	}
	select {
	case err := <-closed:
		if !errors.Is(err, ErrCloseTimeout) {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("Close waited on the stalled reload past its bound")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("Close took %v", took)
	}
	if running, _ := h.store.DaemonRunning(); !running {
		t.Fatal("daemon.lock let go with the reload still stalled")
	}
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
