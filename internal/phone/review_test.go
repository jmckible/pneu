package phone

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/web"
)

// The review's findings (docs/phone.md, "Review fixes"), one test or more
// each.

// dialTLS is a raw TLS connection from the phone, its handshake done.
func (h *harness) dialTLS() (*tls.Conn, error) {
	nc, err := h.dial(context.Background(), "tcp", h.addr())
	if err != nil {
		return nil, err
	}
	tc := tls.Client(nc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain, NextProtos: []string{"http/1.1"}})
	tc.SetDeadline(time.Now().Add(hang))
	if err := tc.Handshake(); err != nil {
		tc.Close()
		return nil, err
	}
	tc.SetDeadline(time.Time{})
	return tc, nil
}

func (h *harness) counts() (pending, conns int) {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	return len(h.s.pending), len(h.s.conns)
}

func (h *harness) waitConns(want int) {
	h.t.Helper()
	deadline := time.Now().Add(hang)
	for {
		p, c := h.counts()
		if p+c == want {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%d pending and %d connections, want %d", p, c, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Q1: the listener holds daemon.lock from Start until Close has closed
// its connections; a second one can't start beside it.
func TestDaemonLock(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	if running, err := h.store.DaemonRunning(); err != nil || !running {
		t.Fatalf("running %v %v", running, err)
	}
	if _, err := h.store.TryDaemonLock(); !errors.Is(err, ErrDaemonRunning) {
		t.Fatalf("taken twice: %v", err)
	}
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	tc, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	h.waitConns(1)
	// While Close runs (a connection being closed), the lock is held.
	var heldDuring atomic.Bool
	h.s.afterClose = func() {
		running, _ := h.store.DaemonRunning()
		heldDuring.Store(running)
	}
	h.s.Close()
	if !heldDuring.Load() {
		t.Fatal("daemon.lock free while the listener was closing")
	}
	if running, err := h.store.DaemonRunning(); err != nil || running {
		t.Fatalf("after Close: running %v %v", running, err)
	}
	// A listener that can't take the lock doesn't start.
	l, err := h.store.TryDaemonLock()
	if err != nil {
		t.Fatal(err)
	}
	defer l.Unlock()
	s2 := New(Config{API: h.api, Port: port, Store: h.store, Handler: func(*Server) http.Handler { return http.NotFoundHandler() }})
	s2.lockWait = 100 * time.Millisecond
	if err := s2.Start(); err == nil {
		s2.Close()
		t.Fatal("started without daemon.lock")
	}
	if err := s2.Reload(1, strings.Repeat("0", 64)); err == nil {
		t.Fatal("a listener that never started acknowledged a reload")
	}
}

// Q2: a connection past whois but still in its handshake is seen by a
// reload: closed (it never gets the certificate) and waited for.
func TestReloadSeesPendingAdmission(t *testing.T) { testmem.Bubble(t, testReloadSeesPendingAdmission) }

func testReloadSeesPendingAdmission(t *testing.T) {
	h := memHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	inWhois := make(chan struct{})
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	defer let() // or a failure leaves the admission for good
	h.s.afterWhois = func() {
		close(inWhois)
		<-release
	}
	errc := make(chan error, 1)
	go func() {
		tc, err := h.dialTLS()
		if err == nil {
			tc.Close()
		}
		errc <- err
	}()
	<-inWhois
	if p, _ := h.counts(); p != 1 {
		t.Fatalf("%d pending", p)
	}
	snap := h.update(func(f *File) error { f.Phones = nil; return nil })
	acked := make(chan error, 1)
	go func() { acked <- h.s.Reload(snap.Generation, snap.Hash) }()
	unanswered(t, acked, "with the admission still in flight")
	at := time.Now()
	let()
	if err := <-acked; err != nil || !time.Now().Equal(at) {
		t.Fatalf("%v after the admission ended: %v", time.Since(at), err)
	}
	if err := <-errc; err == nil {
		t.Fatal("a removed phone's handshake completed")
	}
	h.waitConns(0)
}

// Q3: the certificate loop schedules from the expiry it validated, so a
// pair cleared meanwhile (reconcile, a rename) can't crash it; and a panic
// in the phone listener stops the listener, never the daemon.
func TestNoPanicReachesTheDaemon(t *testing.T) {
	t.Run("pair cleared after fetch", func(t *testing.T) {
		h := newHarness(t, nil)
		var fetched atomic.Int32
		h.s.afterFetch = func() {
			h.s.mu.Lock()
			h.s.pair = nil
			h.s.mu.Unlock()
			fetched.Add(1)
		}
		h.start()
		// The loop went on past the pair it lost, and asked for another.
		waitFor(t, "a second fetch", func() bool { return fetched.Load() >= 2 })
	})
	t.Run("panic in an admission", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		h.pairPhone("iphone", token)
		h.waitState(control.PhoneListening)
		h.s.afterWhois = func() { panic("boom") }
		if tc, err := h.dialTLS(); err == nil {
			tc.Close()
			t.Fatal("handshake after a panic")
		}
		deadline := time.Now().Add(hang)
		for {
			h.s.mu.Lock()
			closed := h.s.closed
			h.s.mu.Unlock()
			if closed {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the listener carried on after a panic")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := h.s.Reload(1, strings.Repeat("0", 64)); err == nil {
			t.Fatal("a stopped listener acknowledged")
		}
	})
	t.Run("panic in a control method", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		h.s.mu.Lock()
		h.s.clear = nil // Reset writes to it: a nil map panics
		h.s.mu.Unlock()
		h.pairPhone("iphone", token)
		if err := h.s.Reset("iphone"); err == nil || !strings.Contains(err.Error(), "internal error") {
			t.Fatalf("%v", err)
		}
	})
}

// Q4: connections are bounded globally and per node, and refused beyond
// the bound before a byte of TLS; renewals are bounded too.
func TestConnectionBounds(t *testing.T) {
	for _, tc := range []struct {
		name         string
		total, node  int
		allowed, try int
	}{{"per node", 10, 2, 2, 3}, {"in all", 2, 10, 2, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.s.maxConns, h.s.maxPerNode = tc.total, tc.node
			h.start()
			h.pairPhone("iphone", token)
			h.waitState(control.PhoneListening)
			var open []*tls.Conn
			defer func() {
				for _, c := range open {
					c.Close()
				}
			}()
			for i := 0; i < tc.allowed; i++ {
				c, err := h.dialTLS()
				if err != nil {
					t.Fatalf("connection %d: %v", i+1, err)
				}
				open = append(open, c)
			}
			h.waitConns(tc.allowed)
			nc, err := net.Dial("tcp", h.addr())
			if err != nil {
				t.Fatal(err)
			}
			cc := &countingConn{Conn: nc}
			tlc := tls.Client(cc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain})
			tlc.SetDeadline(time.Now().Add(hang))
			if err := tlc.Handshake(); err == nil {
				t.Fatal("a connection over the bound completed its handshake")
			}
			tlc.Close()
			if n := cc.read(); n != 0 {
				t.Fatalf("%d bytes sent over the bound", n)
			}
			// One closes; the next fits.
			open[0].Close()
			open = open[1:]
			h.waitConns(tc.allowed - 1)
			c, err := h.dialTLS()
			if err != nil {
				t.Fatalf("after one closed: %v", err)
			}
			open = append(open, c)
		})
	}
	t.Run("renewals", func(t *testing.T) {
		testmem.Bubble(t, func(t *testing.T) {
			h := memHarness(t, nil)
			h.s.maxRenewals = 2
			h.s.lease = 2 * time.Second
			h.s.renewBelow = 2 * time.Second // every connection due at every sweep
			h.start()
			h.pairPhone("iphone", token)
			h.waitState(control.PhoneListening)
			var open []*tls.Conn
			for range 6 {
				c, err := h.dialTLS()
				if err != nil {
					t.Fatal(err)
				}
				open = append(open, c)
			}
			defer func() {
				for _, c := range open {
					c.Close()
				}
			}()
			h.waitConns(6)
			var now, peak, calls atomic.Int32
			h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
				n := now.Add(1)
				defer now.Add(-1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				calls.Add(1)
				time.Sleep(30 * time.Millisecond)
				return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
			})
			waitFor(t, "two rounds of renewals", func() bool { return calls.Load() >= 12 })
			if p := peak.Load(); p != 2 {
				t.Fatalf("%d renewals at once with 6 due, bound 2", p)
			}
		})
	})
}

// Q6: a new consented name stops the old one at once: before the reload
// is acknowledged, Host and the state no longer name it and its
// connections are closed and waited for.
func TestRenameClosesOldName(t *testing.T) { testmem.Bubble(t, testRenameClosesOldName) }

func testRenameClosesOldName(t *testing.T) {
	h := memHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	tc, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	h.waitRegistered(1)
	conn, at := h.last(), time.Now()
	h.api.SetDomains(domain, "other.tailnet-example.ts.net")
	snap := h.update(func(f *File) error {
		f.Consent = &Consent{Domain: "other.tailnet-example.ts.net", At: time.Now().UTC().Truncate(time.Second)}
		return nil
	})
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil {
		t.Fatal(err)
	}
	// The new name may be up already (its certificate asked for at once),
	// the old one never.
	if host := h.s.Host(); host == hostPort {
		t.Fatalf("Host %q after the rename", host)
	}
	if st, d := h.s.State(); d == domain {
		t.Fatalf("state %s %q after the rename", st, d)
	}
	if _, c := h.counts(); c != 0 {
		t.Fatalf("%d connections after the rename's ack", c)
	}
	goneAt(t, tc, conn, at, "after the rename")
	// A handshake for the old name is refused.
	nc, err := h.dial(context.Background(), "tcp", h.addr())
	if err == nil {
		old := tls.Client(nc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain})
		old.SetDeadline(time.Now().Add(hang))
		if old.Handshake() == nil {
			t.Fatal("the old name's handshake completed")
		}
		old.Close()
	}
}

// Q5: whois knowing no node at the address (a definitive negative) closes
// at once, like a refusal, well before the lease would; a whois that
// doesn't answer leaves the lease to run out.
func TestDefinitiveNegativeRevokes(t *testing.T) {
	for _, mode := range []string{"refused", "no match", "silent"} {
		t.Run(mode, func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				h := memHarness(t, nil)
				h.s.lease = 1500 * time.Millisecond
				h.s.renewBelow = 1500 * time.Millisecond
				h.start()
				h.pairPhone("iphone", token)
				h.waitState(control.PhoneListening)
				tc, err := h.dialTLS()
				if err != nil {
					t.Fatal(err)
				}
				defer tc.Close()
				h.waitConns(1)
				asked := h.api.WhoisCalls.Load()
				waitFor(t, "a few renewals", func() bool { return h.api.WhoisCalls.Load() >= asked+3 })
				switch mode {
				case "refused":
					h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
						return tailscaletest.WhoIsFor(otherNode, ourUser, a.Addr()), nil
					})
				case "no match":
					h.api.SetWhois(func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
						return tailscale.WhoIs{}, tailscale.ErrNoMatch
					})
				default:
					h.api.SetWhois(func(context.Context, netip.AddrPort) (tailscale.WhoIs, error) {
						return tailscale.WhoIs{}, errors.New("tailscaled: timeout")
					})
				}
				start := time.Now()
				waitGone(t, tc)
				took := time.Since(start)
				if mode == "silent" {
					if took < h.s.lease-h.s.sweep || took > h.s.lease {
						t.Fatalf("closed after %v; a silent whois must leave the lease, renewed a sweep ago at most", took)
					}
					return
				}
				if took > h.s.sweep {
					t.Fatalf("closed after %v, not at the next sweep", took)
				}
			})
		})
	}
}

// Q7: a sweep's renewals read nothing a reload writes: a pairing that
// completes (its connection's record replaced under mu) while renewals
// run is race-free (go test -race).
func TestSweepReloadRace(t *testing.T) {
	h := newHarness(t, nil)
	h.s.sweep = time.Millisecond
	h.s.renewBelow = h.s.lease // every sweep renews
	h.start()
	h.api.SetWhois(func(_ context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		time.Sleep(2 * time.Millisecond) // the read lands after the reload's write
		return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
	})
	for i := range 5 {
		code, _ := NewCode()
		snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
		h.waitState(control.PhoneListening)
		tc, err := h.dialTLS()
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		h.waitConns(1)
		time.Sleep(10 * time.Millisecond)
		r := *snap.Lookup("iphone")
		h.reload(func(f *File) error {
			f.Phones = []Record{{Name: "iphone", Node: phoneNode, State: Paired, Session: SHA(token), Added: r.Added}}
			return nil
		})
		time.Sleep(10 * time.Millisecond)
		tc.Close()
		h.reload(func(f *File) error { f.Phones = nil; return nil })
		h.waitConns(0)
	}
}

// Q8: OPTIONS * reaches the phone's handler and is refused through its
// policy writer, over HTTP/1.1 and HTTP/2; so is a request the listener
// refuses before the handler.
func TestOptionsAsterisk(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)

	tc, err := h.dialTLS()
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	tc.SetDeadline(time.Now().Add(hang))
	if _, err := tc.Write([]byte("OPTIONS * HTTP/1.1\r\nHost: " + hostPort + "\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Pneu-Policy") != string(web.PolicyData) || resp.Header.Get("Allow") != "" {
		t.Fatalf("HTTP/1.1: %d %v", resp.StatusCode, resp.Header)
	}

	r := &http.Request{Method: "OPTIONS", URL: &url.URL{Scheme: "https", Host: hostPort, Opaque: "*"}, Host: hostPort, Header: http.Header{}}
	resp2, body := do(t, h.client(true), r)
	if resp2.ProtoMajor != 2 || resp2.StatusCode != http.StatusBadRequest || resp2.Header.Get("Pneu-Policy") != string(web.PolicyData) {
		t.Fatalf("HTTP/2: %s %d %v %q", resp2.Proto, resp2.StatusCode, resp2.Header, body)
	}

	// A request on no registered connection: refused through the writer.
	rec := httptest.NewRecorder()
	h.s.hs.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "https://"+hostPort+"/", nil))
	if rec.Code != http.StatusForbidden || rec.Header().Get("Pneu-Policy") != string(web.PolicyData) {
		t.Fatalf("untracked: %d %v", rec.Code, rec.Header())
	}
}

// Q9: a try is written before it is judged. A failed write ends the
// pairing; a restart doesn't reopen it, nor one whose try was left open
// or whose counts the daemon never wrote.
func TestTriesSurviveWriteFailure(t *testing.T) {
	restart := func(h *harness) *Server {
		h.s.Close()
		s := New(Config{API: h.api, Port: port, Store: h.store, Handler: func(*Server) http.Handler { return http.NotFoundHandler() }})
		s.listen = h.s.listen
		if err := s.Start(); err != nil {
			h.t.Fatal(err)
		}
		h.t.Cleanup(func() { finish(h.t, s) })
		return s
	}
	for _, fail := range []string{"reservation", "outcome"} {
		t.Run(fail, func(t *testing.T) {
			h := newHarness(t, nil)
			h.start()
			code, _ := NewCode()
			snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
			id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
			var writes atomic.Int32
			h.s.writeFile = func(path string, b []byte) error {
				if n := writes.Add(1); fail == "reservation" || n > 1 {
					return errors.New("disk full")
				}
				return writeAtomic(path, b)
			}
			if e := h.s.EnterCode(id, "ZZZZ-ZZZZ"); e.Outcome != web.PairFailed {
				t.Fatalf("%+v", e)
			}
			if e := h.s.EnterCode(id, code); e.Outcome != web.PairEnded {
				t.Fatalf("after the failure: %+v", e)
			}
			s := restart(h)
			if fail == "outcome" {
				// The try was judged, and its outcome never written: over.
				if e := s.EnterCode(id, code); e.Outcome != web.PairEnded {
					t.Fatalf("after a restart: %+v", e)
				}
				return
			}
			// The try was never judged, so the file's count is exact: a
			// restart gives back no judged try.
			if e := s.EnterCode(id, "ZZZZ-ZZZZ"); e.Outcome != web.PairWrong || e.Left != CodeTries-1 {
				t.Fatalf("after a restart: %+v", e)
			}
		})
	}
	t.Run("never counted", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		code, _ := NewCode()
		// Written while no daemon took it (pneu phone add never does
		// this, but a restore from backup might).
		h.s.Close()
		snap := h.update(func(f *File) error {
			f.Phones = []Record{{Name: "iphone", Node: phoneNode, State: Pairing, Code: CodeHash("iphone", phoneNode, code),
				Expires: time.Now().UTC().Truncate(time.Second).Add(CodeTTL), Added: added()}}
			return nil
		})
		s := restart(h)
		id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
		if e := s.EnterCode(id, code); e.Outcome != web.PairEnded {
			t.Fatalf("%+v", e)
		}
	})
	t.Run("counted survives", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		code, _ := NewCode()
		snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
		id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
		if e := h.s.EnterCode(id, "ZZZZ-ZZZZ"); e.Outcome != web.PairWrong || e.Left != CodeTries-1 {
			t.Fatalf("%+v", e)
		}
		s := restart(h)
		if e := s.EnterCode(id, code); e.Outcome != web.PairRight {
			t.Fatalf("a pairing whose tries were written: %+v", e)
		}
	})
}

// Q10: listening means a listener is installed for the name served; when
// every bind fails the state says so and Host is empty.
func TestBindFailed(t *testing.T) {
	h := newHarness(t, nil)
	var fail atomic.Bool
	fail.Store(true)
	listen := h.s.listen
	var mu sync.Mutex
	h.s.listen = func(network, addr string) (net.Listener, error) {
		mu.Lock()
		defer mu.Unlock()
		if fail.Load() {
			return nil, errors.New("address already in use")
		}
		return listen(network, addr)
	}
	h.start()
	h.waitState(control.PhoneBindFailed)
	if host := h.s.Host(); host != "" {
		t.Fatalf("Host %q with nothing bound", host)
	}
	fail.Store(false)
	h.waitState(control.PhoneListening)
	if st, d := h.s.State(); st != control.PhoneListening || d != domain {
		t.Fatalf("%s %q", st, d)
	}
}
