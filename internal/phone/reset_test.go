package phone

import (
	"bytes"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/web"
)

// Identify carries the record's reset number as the live generation has
// it, and a reload that changes only the number closes the phone's
// connections like any other change to its record: the next request is a
// new connection, judged as the new record.
func TestIdentifyReset(t *testing.T) {
	ids := make(chan web.PhoneID, 8)
	h := newHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := s.Identify(r)
			if !ok {
				http.Error(w, "no", 403)
				return
			}
			ids <- id
			w.Write([]byte("ok"))
		})
	})
	h.start()
	h.reload(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(token), Added: added(), Reset: 5})
		return nil
	})
	h.waitState(control.PhoneListening)
	c := h.client(true)
	if resp, _ := do(t, c, req("GET", "/", "")); resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	if id := <-ids; id.Reset != 5 || id.Session != SHA(token) {
		t.Fatalf("%+v", id)
	}
	h.reload(func(f *File) error { f.Phones[0].Reset++; return nil })
	h.s.mu.Lock()
	n := len(h.s.conns)
	h.s.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d connections registered after the number changed", n)
	}
	c.Transport.(*http.Transport).CloseIdleConnections()
	if resp, _ := do(t, c, req("GET", "/", "")); resp.StatusCode != 200 {
		t.Fatalf("%d", resp.StatusCode)
	}
	if id := <-ids; id.Reset != 6 || id.Session != SHA(token) || !id.Paired {
		t.Fatalf("%+v", id)
	}
}

// A reload in which only a record's reset number changed is no removal
// and no re-pairing: the session still opens pneu, the subscriptions,
// active or pending, stay on file, a send in flight is neither cancelled
// nor joined, and the ledgers are as they were.
func TestResetKeepsPairing(t *testing.T) {
	for _, active := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "active"}[active], func(t *testing.T) {
			release := make(chan struct{})
			g := &gateSender{}
			h := gated(t, g, func(h *harness) { h.s.closeWait = 200 * time.Millisecond })
			a := h.push.SubscribeUnder(t, h.key.PublicKey())
			first := 1
			if active {
				h.confirmed(t, a)
				first = 2
			}
			g.mu.Lock()
			g.before = func(n int) {
				if n == first {
					<-release
				}
			}
			g.mu.Unlock()
			tested := make(chan error, 1)
			if active {
				go func() { tested <- h.s.NotifyTest("iphone") }()
			} else if _, err := h.sub(a, true); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the send", func() bool { return g.count() == first })
			read := func(name string) []byte {
				b, err := os.ReadFile(h.store.path(name))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return b
			}
			before := map[string][]byte{}
			for _, name := range []string{SubsFile, BuzzedFile, SickFile} {
				before[name] = read(name)
			}
			view := h.view(t)

			// The ack comes with the send still held: it isn't joined.
			h.reload(func(f *File) error { f.Phones[0].Reset++; return nil })
			if h.jobs() != 1 {
				t.Fatalf("%d sends after the ack", h.jobs())
			}
			h.s.nmu.Lock()
			for j := range h.s.nsends {
				if j.ctx.Err() != nil {
					t.Error("a send was cancelled")
				}
			}
			h.s.nmu.Unlock()
			for name, b := range before {
				if got := read(name); !bytes.Equal(got, b) {
					t.Errorf("%s changed:\n%s\n%s", name, b, got)
				}
			}
			if v := h.view(t); v != view {
				t.Errorf("the view %+v, was %+v", v, view)
			}
			// The id the page now has carries the new number; the
			// subscriptions are the same pairing's.
			id := h.id
			id.Reset = 1
			if v := h.s.NotifyState(id); v != view {
				t.Errorf("the view by the new id %+v", v)
			}

			close(release)
			if active {
				if err := <-tested; err != nil {
					t.Fatalf("the test send: %v", err)
				}
			} else if _, err := confirmPending(h.s, "iphone", h.number(t)); err != nil {
				t.Fatalf("the pending subscription after the reload: %v", err)
			}
			if p := h.file(t)["iphone"]; p == nil || p.Active == nil {
				t.Fatalf("not active after: %+v", p)
			}

			// The session still opens pneu.
			resp, _ := do(t, h.client(false), req("GET", "/", "", func(r *http.Request) {
				r.AddCookie(&http.Cookie{Name: web.PhoneCookie, Value: tok})
			}, nav))
			if resp.StatusCode != 200 || resp.Header.Get(web.PolicyHeader) != "phone-app" {
				t.Fatalf("the session after a reset: %d %v", resp.StatusCode, resp.Header)
			}
		})
	}
}
