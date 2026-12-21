package phone

import (
	"strings"
	"testing"
	"time"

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
	if c.Outcome != web.ContinueSet || !ValidHash(c.Handoff) || c.Handoff == conf.Session {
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
			if got.Outcome != web.HandoffSet || SHA(got.Token) != id.Session {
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
