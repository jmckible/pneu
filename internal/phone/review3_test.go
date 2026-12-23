package phone

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/peer"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/web"
)

// The third review's findings (docs/phone.md, "Review fixes", U1–U6).

// jumpClock is a wall clock a test can move forward, as a suspend does.
type jumpClock struct{ off atomic.Int64 }

func (j *jumpClock) now() time.Time {
	return time.Now().Round(0).Add(time.Duration(j.off.Load()))
}

func (j *jumpClock) jump(d time.Duration) { j.off.Add(int64(d)) }

// lease is the lease clock on the same wall clock: jump moves the wall
// clock alone, forward as a suspend does (the awake monotonic clock
// stopped) or backward as a step does (it ran on).
func (j *jumpClock) lease() peer.Clock {
	return peer.Clock{Wall: j.now, Mono: func() time.Duration { return time.Since(testStart) }}
}

var testStart = time.Now()

// U1: the clock is the wall clock without Go's monotonic reading, which
// stops in suspend; so is every deadline made from it.
func TestWallClockDeadlines(t *testing.T) {
	h := newHarness(t, nil)
	if s := h.s.now().String(); strings.Contains(s, "m=") {
		t.Fatalf("the clock carries a monotonic reading: %s", s)
	}
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	tc, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	h.waitConns(1) // leases: peer.TestDeadline
}

// U1: a lease is checked at use against the wall clock: after a jump past
// it, with whois silent so nothing renews, the connection admits nothing.
// A pairing's ten minutes are wall-clock minutes too.
func TestClockJump(t *testing.T) {
	t.Run("lease", func(t *testing.T) {
		h := newHarness(t, nil)
		var clk jumpClock
		h.s.now, h.s.clock = clk.now, clk.lease()
		h.start()
		h.pairPhone("iphone", token)
		h.waitState(control.PhoneListening)
		c := h.client(false)
		if resp, _ := do(t, c, req("GET", "/", "", session, nav)); resp.StatusCode != 200 {
			t.Fatalf("before: %d", resp.StatusCode)
		}
		h.api.SetWhois(func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
			return tailscale.WhoIs{}, errors.New("tailscaled: timeout")
		})
		clk.jump(2 * time.Hour)
		resp, err := c.Do(req("GET", "/", "", session, nav))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				t.Fatal("a lease from before the jump still admitted a request")
			}
		}
	})
	t.Run("pairing", func(t *testing.T) {
		h := newHarness(t, nil)
		var clk jumpClock
		h.s.now = clk.now
		h.start()
		code, _ := NewCode()
		snap := h.pairingPhone("iphone", code, clk.now().Add(CodeTTL))
		id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
		e := h.s.EnterCode(id, code)
		if e.Outcome != web.PairRight {
			t.Fatalf("%+v", e)
		}
		clk.jump(AttemptTTL + time.Minute)
		if _, err := h.s.Confirm("iphone", e.Number); err == nil {
			t.Fatal("confirmed past the attempt's ten wall-clock minutes")
		}
		if c := h.s.Continue(id, e.Attempt); c.Outcome != web.ContinueGone {
			t.Fatalf("continue past the ten minutes: %+v", c)
		}
	})
}

// U1: a wake closes every connection admitted before it and ends every
// pairing in progress, on disk too.
func TestWoke(t *testing.T) { testmem.Bubble(t, testWoke) }

func testWoke(t *testing.T) {
	h := memHarness(t, nil)
	h.start()
	code, _ := NewCode()
	snap := h.reload(func(f *File) error {
		f.Phones = []Record{
			{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(token), Added: added()},
			{Name: "ipad", Node: otherNode, State: Pairing, Code: CodeHash("ipad", otherNode, code),
				Expires: time.Now().UTC().Truncate(time.Second).Add(CodeTTL), Added: added()},
		}
		return nil
	})
	h.waitState(control.PhoneListening)
	tc, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	h.waitRegistered(1)
	conn, at := h.last(), time.Now()
	h.s.Woke(3 * time.Hour)
	goneAt(t, tc, conn, at, "after a wake")
	id := web.PhoneID{Name: "ipad", Node: otherNode, Pairing: snap.Lookup("ipad").Code}
	if e := h.s.EnterCode(id, code); e.Outcome != web.PairEnded {
		t.Fatalf("a pairing across a wake: %+v", e)
	}
	h.s.Close()
	s := restartOn(h)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	if e := s.EnterCode(id, code); e.Outcome != web.PairEnded {
		t.Fatalf("after a restart: %+v", e)
	}
	// The phone reconnects through whois.
	h.s = s
	h.waitState(control.PhoneListening)
	if tc, err := h.dialTLS(); err != nil {
		t.Fatalf("reconnecting after the wake: %v", err)
	} else {
		tc.Close()
	}
}

// U2: phones.json unreadable at start (a bad mode) with the pairing file
// gone: the listener doesn't start and lets daemon.lock go, so no reload
// can later take the generation's codes as new; the restart after the
// mode is fixed counts them as over.
func TestUnreadableAtStart(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	code, _ := NewCode()
	snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
	for range CodeTries {
		h.s.EnterCode(id, "ZZZZ-ZZZZ")
	}
	h.s.Close()
	phones := h.store.path(PhonesFile)
	if err := os.Chmod(phones, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.store.path(PairingFile)); err != nil {
		t.Fatal(err)
	}
	s := restartOn(h)
	if err := s.Start(); err == nil {
		t.Fatal("started on an unreadable phones.json")
	}
	if running, err := h.store.DaemonRunning(); err != nil || running {
		t.Fatalf("daemon.lock kept after a failed start (%v %v)", running, err)
	}
	if err := os.Chmod(phones, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(snap.Generation, snap.Hash); err == nil {
		t.Fatal("a listener that didn't start acknowledged a reload")
	}
	if e := s.EnterCode(id, code); e.Outcome == web.PairRight {
		t.Fatal("an exhausted code reopened")
	}
	s3 := restartOn(h)
	if err := s3.Start(); err != nil {
		t.Fatal(err)
	}
	if e := s3.EnterCode(id, code); e.Outcome != web.PairEnded {
		t.Fatalf("after the restart: %+v", e)
	}
}

// U3: Close's bound runs from its entry and covers the listener's own
// I/O (a certificate request is cancelled, not waited out) and the
// control calls (a confirm stalled on the pairing file returns at once,
// and Close gives up on it within the bound, keeping daemon.lock).
func TestCloseBound(t *testing.T) {
	t.Run("certificate request", func(t *testing.T) {
		testmem.Bubble(t, func(t *testing.T) {
			h := memHarness(t, nil)
			var asked atomic.Int32
			var cancelled atomic.Bool
			h.api.SetCert(func(ctx context.Context, _ string, _ time.Duration) ([]byte, error) {
				asked.Add(1)
				<-ctx.Done()
				cancelled.Store(true)
				return nil, ctx.Err()
			})
			h.s.joinWait = hang // under the request's own limit, tailscale.CertTimeout
			h.start()
			waitFor(t, "the request", func() bool { return asked.Load() != 0 })
			at := time.Now()
			err := h.s.Close()
			if d := time.Since(at); !cancelled.Load() || err != nil || d != 0 {
				t.Fatalf("cancelled %v, Close after %v: %v", cancelled.Load(), d, err)
			}
			waitLockFree(t, h.store)
		})
	})
	t.Run("stalled confirm", func(t *testing.T) {
		testmem.Bubble(t, func(t *testing.T) {
			h := memHarness(t, nil)
			h.s.joinWait = 300 * time.Millisecond
			h.s.sweep = time.Hour // a sweep blocked on the pairing file's lock would stop the bubble's clock, as anything else that came to would: Bubble's watchdog ends that
			h.start()
			code, _ := NewCode()
			snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
			id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
			e := h.s.EnterCode(id, code)
			if e.Outcome != web.PairRight {
				t.Fatalf("%+v", e)
			}
			stall := make(chan struct{})
			defer close(stall)
			writing := make(chan struct{}, 1)
			h.s.writeFile = func(string, []byte) error {
				writing <- struct{}{}
				<-stall
				return errors.New("disk gone")
			}
			returned := make(chan error, 1)
			go func() {
				_, err := h.s.Confirm("iphone", e.Number)
				returned <- err
			}()
			<-writing
			start := time.Now()
			closed := make(chan error, 1)
			go func() { closed <- h.s.Close() }()
			if err := <-returned; err == nil {
				t.Fatal("a stalled confirm succeeded")
			}
			if took := time.Since(start); took != 0 {
				t.Fatalf("a control call stalled on the pairing file held up shutdown for %v", took)
			}
			err := <-closed
			if took := time.Since(start); took != h.s.joinWait {
				t.Fatalf("Close took %v", took)
			}
			if !errors.Is(err, ErrCloseTimeout) {
				t.Fatalf("Close: %v", err)
			}
			if running, _ := h.store.DaemonRunning(); !running {
				t.Fatal("daemon.lock let go with a pairing write still in flight")
			}
		})
	})
}

// U4: a path the mux canonicalizes reaches its redirect, which the phone
// writer refuses; the log names the refusal, never the path.
func TestNoPathLogged(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	buf := captureLog(t)
	const marker = "MARKERp4th"
	// A launch reaches pages only (step 3b), so this one is refused before
	// the mux; a navigation from the app's own page reaches the redirect.
	if resp, _ := do(t, h.client(false), req("GET", "/x/../"+marker+"//", "", session, nav)); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("launch: %d", resp.StatusCode)
	}
	inApp := func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
	}
	resp, _ := do(t, h.client(false), req("GET", "/x/../"+marker+"//", "", session, inApp))
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("%d", resp.StatusCode)
	}
	waitLog(t, buf, "phone: refused a ")
	if strings.Contains(buf.String(), marker) {
		t.Fatalf("the request's path reached the log:\n%s", buf)
	}
}

// U6: a failed request for a name no longer consented records nothing,
// and the new name starts without its backoff.
func TestRenameResetsBackoff(t *testing.T) {
	h := newHarness(t, nil)
	h.s.backoffMin = time.Hour
	const newName = "other.tailnet-example.ts.net"
	gate := make(chan struct{})
	var oldAsked atomic.Int32
	issue := h.ca.For(30 * 24 * time.Hour)
	h.api.SetCert(func(ctx context.Context, d string, m time.Duration) ([]byte, error) {
		if d == domain {
			oldAsked.Add(1)
			<-gate
			return nil, errors.New("tailscaled: 500")
		}
		return issue(ctx, d, m)
	})
	h.api.SetDomains(domain, newName)
	h.start()
	for oldAsked.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	snap := h.update(func(f *File) error {
		f.Consent = &Consent{Domain: newName, At: time.Now().UTC().Truncate(time.Second)}
		return nil
	})
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil {
		t.Fatal(err)
	}
	close(gate) // the old name's request fails now
	deadline := time.Now().Add(hang)
	for {
		st, d := h.s.State()
		if st == control.PhoneListening && d == newName {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the new name inherited the old one's backoff: %s %q", st, d)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Another failed request for the old name, now stale: it records
	// nothing and isn't a failure the loop would back off on.
	if r, _ := h.s.fetch(domain); r != fetchStale {
		t.Fatalf("a stale name's failure: %v", r)
	}
	h.s.mu.Lock()
	certErr := h.s.certErr
	h.s.mu.Unlock()
	if certErr != "" {
		t.Fatalf("the old name's failure was recorded: %s", certErr)
	}
}

// U6: the old name failed while it was still the consented one, so its
// backoff is real; a rename starts the new name without it.
func TestRenameAfterFailure(t *testing.T) {
	h := newHarness(t, nil)
	h.s.backoffMin = time.Hour
	const newName = "other.tailnet-example.ts.net"
	issue := h.ca.For(30 * 24 * time.Hour)
	h.api.SetCert(func(ctx context.Context, d string, m time.Duration) ([]byte, error) {
		if d == domain {
			return nil, errors.New("tailscaled: 500")
		}
		return issue(ctx, d, m)
	})
	h.api.SetDomains(domain, newName)
	h.start()
	deadline := time.Now().Add(hang)
	for {
		h.s.mu.Lock()
		failed := h.s.certErr != ""
		h.s.mu.Unlock()
		if failed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the old name's request never failed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap := h.update(func(f *File) error {
		f.Consent = &Consent{Domain: newName, At: time.Now().UTC().Truncate(time.Second)}
		return nil
	})
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(hang)
	for {
		st, d := h.s.State()
		if st == control.PhoneListening && d == newName {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the new name inherited the old one's backoff: %s %q", st, d)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
