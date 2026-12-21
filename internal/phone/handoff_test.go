package phone

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/web"
)

// handoffPairing pairs "iphone" through the daemon's own steps, up to the
// record written paired, and answers the id a request on its connection
// is identified as, and Continue's handoff.
func handoffPairing(t *testing.T, h *harness) (web.PhoneID, string, string) {
	t.Helper()
	code, _ := NewCode()
	snap := h.pairingPhone("iphone", code, h.s.now().Add(CodeTTL))
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
	e := h.s.EnterCode(id, code)
	if e.Outcome != web.PairRight {
		t.Fatalf("code: %+v", e)
	}
	conf, err := h.s.Confirm("iphone", e.Number)
	if err != nil {
		t.Fatal(err)
	}
	h.reload(func(f *File) error {
		r := f.Lookup("iphone")
		r.State, r.Code, r.Expires, r.Session = Paired, "", time.Time{}, conf.Session
		return nil
	})
	paired := web.PhoneID{Name: "iphone", Node: phoneNode, Paired: true, Session: conf.Session}
	c := h.s.Continue(paired, e.Attempt)
	if c.Outcome != web.ContinueSet || !ValidHash(c.Handoff) || SHA(c.Handoff) == conf.Session {
		t.Fatalf("continue: %+v", c)
	}
	return paired, c.Handoff, e.Attempt
}

// A handoff's states (docs/phone.md, "As built: pairing by QR"): live and
// exchanged for the session as often as asked until the session is seen,
// so an answer lost on the way leaves the app a way in; then spent.
// Expired, unknown, another record's, after a removal, a wake or a
// restart: gone.
func TestHandoff(t *testing.T) {
	gone := web.PairHandoff{Outcome: web.HandoffGone}
	t.Run("fresh, a lost answer, then spent", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		id, hand, _ := handoffPairing(t, h)
		if got := h.s.Handoff(id, hand, false); got.Outcome != web.HandoffLive || got.Token != "" {
			t.Fatalf("check: %+v", got)
		}
		var tok string
		for i := range 2 {
			got := h.s.Handoff(id, hand, true)
			if got.Outcome != web.HandoffSet || SHA(got.Token) != id.Session || got.Token == hand {
				t.Fatalf("exchange %d: %+v", i, got)
			}
			tok = got.Token
		}
		// Seen with another session, or none: nothing spent.
		other := id
		other.Session = SHA("other")
		h.s.SessionSeen(other)
		h.s.SessionSeen(web.PhoneID{Name: "iphone", Node: phoneNode})
		if got := h.s.Handoff(id, hand, true); got.Token != tok {
			t.Fatalf("spent by another session: %+v", got)
		}
		h.s.SessionSeen(id)
		if got := h.s.Handoff(id, hand, true); got != gone {
			t.Fatalf("after the session was seen: %+v", got)
		}
		if got := h.s.Handoff(id, hand, false); got != gone {
			t.Fatalf("checked after the session was seen: %+v", got)
		}
	})
	t.Run("two presses, each handoff good", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		id, first, attempt := handoffPairing(t, h)
		c := h.s.Continue(id, attempt)
		if c.Outcome != web.ContinueSet || c.Handoff == first {
			t.Fatalf("second press: %+v", c)
		}
		for _, hand := range []string{first, c.Handoff} {
			if got := h.s.Handoff(id, hand, true); got.Outcome != web.HandoffSet {
				t.Fatalf("%s: %+v", hand, got)
			}
		}
		// Past the bound, the oldest goes.
		for range maxHandoffs {
			h.s.Continue(id, attempt)
		}
		if got := h.s.Handoff(id, first, false); got != gone {
			t.Fatalf("the oldest past the bound: %+v", got)
		}
	})
	t.Run("expired", func(t *testing.T) {
		h := newHarness(t, nil)
		var clk jumpClock
		h.s.now = clk.now
		h.start()
		id, hand, _ := handoffPairing(t, h)
		clk.jump(HandoffTTL - time.Second)
		if got := h.s.Handoff(id, hand, false); got.Outcome != web.HandoffLive {
			t.Fatalf("inside its ten minutes: %+v", got)
		}
		clk.jump(time.Second)
		if got := h.s.Handoff(id, hand, true); got != gone {
			t.Fatalf("at its ten minutes: %+v", got)
		}
	})
	t.Run("ten minutes from its Continue, not from the code", func(t *testing.T) {
		h := newHarness(t, nil)
		var clk jumpClock
		h.s.now = clk.now
		h.start()
		id, first, attempt := handoffPairing(t, h)
		clk.jump(9 * time.Minute)
		c := h.s.Continue(id, attempt)
		if c.Outcome != web.ContinueSet {
			t.Fatalf("a press at nine minutes: %+v", c)
		}
		clk.jump(9 * time.Minute)
		if got := h.s.Handoff(id, first, false); got != gone {
			t.Fatalf("the first, at eighteen minutes: %+v", got)
		}
		if got := h.s.Handoff(id, c.Handoff, false); got.Outcome != web.HandoffLive {
			t.Fatalf("the second, nine minutes after its press: %+v", got)
		}
		clk.jump(time.Minute)
		if got := h.s.Handoff(id, c.Handoff, true); got != gone {
			t.Fatalf("the second at its ten minutes: %+v", got)
		}
	})
	t.Run("unknown, malformed, another record's, a pairing connection's", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		id, hand, _ := handoffPairing(t, h)
		for name, c := range map[string]struct {
			id   web.PhoneID
			hand string
		}{
			"unknown":            {id, strings.Repeat("ab", 32)},
			"upper case":         {id, strings.ToUpper(hand)},
			"short":              {id, hand[:63]},
			"another name":       {web.PhoneID{Name: "ipad", Node: phoneNode, Paired: true, Session: id.Session}, hand},
			"another node":       {web.PhoneID{Name: "iphone", Node: otherNode, Paired: true, Session: id.Session}, hand},
			"another session":    {web.PhoneID{Name: "iphone", Node: phoneNode, Paired: true, Session: SHA("x")}, hand},
			"still pairing (id)": {web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: SHA("x")}, hand},
		} {
			if got := h.s.Handoff(c.id, c.hand, true); got != gone {
				t.Errorf("%s: %+v", name, got)
			}
		}
		if got := h.s.Handoff(id, hand, true); got.Outcome != web.HandoffSet {
			t.Fatalf("the right one after: %+v", got)
		}
	})
	t.Run("Continue only for a connection admitted as the paired record", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		id, _, attempt := handoffPairing(t, h)
		h.s.pmu.Lock()
		before, code := len(h.s.attempts["iphone"].handoffs), h.s.attempts["iphone"].code
		h.s.pmu.Unlock()
		for name, who := range map[string]web.PhoneID{
			"still pairing (id)": {Name: "iphone", Node: phoneNode, Pairing: code},
			"another session":    {Name: "iphone", Node: phoneNode, Paired: true, Session: SHA("x")},
			"no session":         {Name: "iphone", Node: phoneNode, Paired: true},
			"another node":       {Name: "iphone", Node: otherNode, Paired: true, Session: id.Session},
		} {
			if c := h.s.Continue(who, attempt); c.Outcome != web.ContinueGone || c.Handoff != "" {
				t.Errorf("%s: %+v", name, c)
			}
		}
		h.s.pmu.Lock()
		after := len(h.s.attempts["iphone"].handoffs)
		h.s.pmu.Unlock()
		if after != before {
			t.Fatalf("%d handoffs made for other connections", after-before)
		}
	})
	t.Run("after a removal", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		id, hand, _ := handoffPairing(t, h)
		h.reload(func(f *File) error {
			f.Phones = nil
			return nil
		})
		if got := h.s.Handoff(id, hand, true); got != gone {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("after a re-pairing of the name", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		id, hand, _ := handoffPairing(t, h)
		h.reload(func(f *File) error {
			f.Lookup("iphone").Session = SHA("again")
			return nil
		})
		again := id
		again.Session = SHA("again")
		for _, who := range []web.PhoneID{id, again} {
			if got := h.s.Handoff(who, hand, true); got != gone {
				t.Fatalf("%+v: %+v", who, got)
			}
		}
	})
	t.Run("after a wake", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		id, hand, _ := handoffPairing(t, h)
		h.s.Woke(time.Hour)
		if got := h.s.Handoff(id, hand, true); got != gone {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("after a restart", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		id, hand, _ := handoffPairing(t, h)
		h.s.Close()
		s := restartOn(h)
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		if got := s.Handoff(id, hand, true); got != gone {
			t.Fatalf("%+v", got)
		}
	})
}

// Nothing of a pairing's secrets reaches the log: the code, the attempt's
// secret, the number, a handoff token or the session token, through every
// step from the code to the session seen.
func TestHandoffLogsNoSecret(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	h := newHarness(t, nil)
	h.start()
	code, shown := NewCode()
	snap := h.pairingPhone("iphone", code, h.s.now().Add(CodeTTL))
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
	h.s.EnterCode(id, "WRNG-CODE")
	e := h.s.EnterCode(id, code)
	if e.Outcome != web.PairRight {
		t.Fatalf("code: %+v", e)
	}
	h.s.Confirm("iphone", "000000")
	conf, err := h.s.Confirm("iphone", e.Number)
	if err != nil {
		t.Fatal(err)
	}
	h.reload(func(f *File) error {
		r := f.Lookup("iphone")
		r.State, r.Code, r.Expires, r.Session = Paired, "", time.Time{}, conf.Session
		return nil
	})
	paired := web.PhoneID{Name: "iphone", Node: phoneNode, Paired: true, Session: conf.Session}
	var secrets []string
	for range 2 {
		c := h.s.Continue(paired, e.Attempt)
		got := h.s.Handoff(paired, c.Handoff, true)
		if got.Outcome != web.HandoffSet {
			t.Fatalf("handoff: %+v", got)
		}
		secrets = append(secrets, c.Handoff, got.Token)
	}
	h.s.SessionSeen(paired)
	secrets = append(secrets, code, shown, strings.ReplaceAll(shown, "-", ""), e.Attempt, e.Number)
	out := buf.String()
	if !strings.Contains(out, "phone iphone:") {
		t.Fatalf("nothing logged: %q", out)
	}
	for _, sec := range secrets {
		if sec != "" && strings.Contains(strings.ToLower(out), strings.ToLower(sec)) {
			t.Errorf("the log carries a secret %q:\n%s", sec, out)
		}
	}
}

// An attempt nobody finishes is forgotten at its end, its session token
// with it, by the sweep alone: AttemptTTL from the code with no Continue,
// or the last handoff's ten minutes. A wake's lost pairing is named by
// a reload for AttemptTTL from the wake, and then no more.
func TestAttemptForgotten(t *testing.T) {
	held := func(h *harness) bool {
		h.s.pmu.Lock()
		defer h.s.pmu.Unlock()
		return h.s.attempts["iphone"] != nil
	}
	t.Run("a handoff never exchanged", func(t *testing.T) {
		h := newHarness(t, nil)
		var clk jumpClock
		h.s.now = clk.now
		h.start()
		id, _, attempt := handoffPairing(t, h)
		clk.jump(5 * time.Minute)
		if c := h.s.Continue(id, attempt); c.Outcome != web.ContinueSet {
			t.Fatalf("second press: %+v", c)
		}
		clk.jump(HandoffTTL - time.Second)
		h.s.sweepOnce()
		if !held(h) {
			t.Fatal("forgotten before the last handoff's ten minutes")
		}
		clk.jump(time.Second)
		h.s.sweepOnce()
		if held(h) {
			t.Fatal("still held after the last handoff's ten minutes")
		}
	})
	t.Run("no Continue", func(t *testing.T) {
		h := newHarness(t, nil)
		var clk jumpClock
		h.s.now = clk.now
		h.start()
		confirmed(t, h)
		clk.jump(AttemptTTL - time.Second)
		h.s.sweepOnce()
		if !held(h) {
			t.Fatal("forgotten before its ten minutes")
		}
		clk.jump(time.Second)
		h.s.sweepOnce()
		if held(h) {
			t.Fatal("still held after its ten minutes")
		}
	})
	t.Run("a wake's lost pairing", func(t *testing.T) {
		h := newHarness(t, nil)
		var clk jumpClock
		h.s.now = clk.now
		h.start()
		session, _ := confirmed(t, h)
		h.s.Woke(time.Hour)
		snap := writePaired(h, session)
		var ie *control.InterruptedError
		if err := h.s.Reload(snap.Generation, snap.Hash); !errors.As(err, &ie) {
			t.Fatalf("reload after the wake: %v", err)
		}
		clk.jump(AttemptTTL)
		snap = h.update(func(f *File) error { return nil })
		if err := h.s.Reload(snap.Generation, snap.Hash); err != nil {
			t.Fatalf("a reload ten minutes after the wake: %v", err)
		}
		h.s.pmu.Lock()
		n := len(h.s.lost)
		h.s.pmu.Unlock()
		if n != 0 {
			t.Fatalf("%d lost pairings held", n)
		}
	})
}
