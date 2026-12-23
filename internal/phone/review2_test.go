package phone

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/testpark"
	"github.com/jmckible/pneu/internal/web"
)

// The second review's findings (docs/phone.md, "Review fixes", T1–T10).

// restartOn is a fresh Server on h's store and fake, not started.
func restartOn(h *harness) *Server {
	s := New(Config{API: h.api, Port: port, Store: h.store, Handler: func(*Server) http.Handler { return http.NotFoundHandler() }})
	s.listen = h.s.listen
	s.reconcile, s.sweep = 50*time.Millisecond, 50*time.Millisecond
	h.t.Cleanup(func() { finish(h.t, s) })
	return s
}

// waitGone waits for the connection to be closed by the server, which has
// nothing to say on it first.
func waitGone(t *testing.T, c net.Conn) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(hang))
	n, err := c.Read(make([]byte, 64))
	var ne net.Error
	switch {
	case n != 0:
		t.Fatalf("%d bytes on a connection that should have closed", n)
	case errors.As(err, &ne) && ne.Timeout():
		t.Fatal("the socket is still open")
	}
}

// waitLockFree waits until daemon.lock can be taken, and takes it.
func waitLockFree(t *testing.T, store Store) {
	t.Helper()
	deadline := time.Now().Add(hang)
	for {
		l, err := store.TryDaemonLock()
		if err == nil {
			l.Unlock()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon.lock never released: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// T1: a reload while Start is still reading the ledger is refused, so it
// can't count an exhausted code's tries again from zero.
func TestStartBarrier(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	code, _ := NewCode()
	snap := h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
	id := web.PhoneID{Name: "iphone", Node: phoneNode, Pairing: snap.Lookup("iphone").Code}
	for range CodeTries {
		h.s.EnterCode(id, "ZZZZ-ZZZZ")
	}
	if e := h.s.EnterCode(id, code); e.Outcome != web.PairEnded {
		t.Fatalf("%+v", e)
	}
	h.s.Close()

	s := restartOn(h)
	var reloadErr error
	reloaded := false
	s.afterLock = func() {
		// What a pneu phone command could send the moment the new daemon
		// holds its lock.
		cur, err := h.store.Load()
		if err != nil {
			t.Error(err)
			return
		}
		reloaded = true
		reloadErr = s.Reload(cur.Generation, cur.Hash)
		// Refused at the barrier: nothing installed before the ledger.
		s.mu.Lock()
		gen := s.file.Generation
		s.mu.Unlock()
		if gen != 0 {
			t.Errorf("a reload before the barrier installed generation %d", gen)
		}
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	if !reloaded || reloadErr == nil {
		t.Fatalf("a reload during startup was acknowledged (%v)", reloadErr)
	}
	if e := s.EnterCode(id, code); e.Outcome != web.PairEnded {
		t.Fatalf("an exhausted code after the startup race: %+v", e)
	}
	// After the barrier, reloads are served.
	cur, _ := h.store.Load()
	if err := s.Reload(cur.Generation, cur.Hash); err != nil {
		t.Fatal(err)
	}
}

// T1, the second guard: a ledger not yet read is never written, whoever
// asks.
func TestLedgerUnread(t *testing.T) {
	h := newHarness(t, nil)
	s := restartOn(h)
	s.pmu.Lock()
	err := s.saveTriesLocked()
	s.pmu.Unlock()
	if !errors.Is(err, errNoLedger) {
		t.Fatalf("an unread ledger written: %v", err)
	}
	if _, err := os.Stat(h.store.path(PairingFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pairing file: %v", err)
	}
}

// T2: a rename whose old connection's handler outlasts the wait isn't
// acknowledged by a retry of the same generation while it still runs.
func TestRenameRetryWaits(t *testing.T) { testmem.Bubble(t, testRenameRetryWaits) }

func testRenameRetryWaits(t *testing.T) {
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	defer let() // or a failure leaves the handler for good
	entered := make(chan struct{}, 1)
	h := memHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, ok := s.Identify(r); !ok {
				http.Error(w, "no", 403)
				return
			}
			entered <- struct{}{}
			<-release
		})
	})
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	go func() {
		if resp, err := h.client(false).Do(req("GET", "/", "")); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	h.s.closeWait = 200 * time.Millisecond
	h.api.SetDomains(domain, "other.tailnet-example.ts.net")
	snap := h.update(func(f *File) error {
		f.Consent = &Consent{Domain: "other.tailnet-example.ts.net", At: time.Now().UTC().Truncate(time.Second)}
		return nil
	})
	at := time.Now()
	if err := h.s.Reload(snap.Generation, snap.Hash); err == nil {
		t.Fatal("acknowledged with the old name's handler running")
	}
	if err := h.s.Reload(snap.Generation, snap.Hash); err == nil {
		t.Fatal("the retry acknowledged with the old name's handler running")
	}
	if d := time.Since(at); d != 2*h.s.closeWait {
		t.Fatalf("two reloads gave up after %v, want twice %v", d, h.s.closeWait)
	}
	h.s.closeWait = hang
	at = time.Now()
	let()
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil || !time.Now().Equal(at) {
		t.Fatalf("%v after the handler returned: %v", time.Since(at), err)
	}
}

// T3: Close joins admitted handlers and fences the pairing file before it
// releases daemon.lock; past its bound it keeps the lock, and a handler
// that wakes later writes nothing. Every Close caller waits for the same
// completion.
func TestCloseJoins(t *testing.T) {
	t.Run("stalled writer", func(t *testing.T) { testmem.Bubble(t, testCloseStalledWriter) })
	t.Run("joined", func(t *testing.T) { testmem.Bubble(t, testCloseJoined) })
	t.Run("every caller waits", testCloseEveryCaller)
}

func testCloseStalledWriter(t *testing.T) {
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	defer let() // or a failure leaves the handler for good
	entered := make(chan struct{}, 1)
	outcome := make(chan web.PairOutcome, 1)
	h := memHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := s.Identify(r)
			if !ok {
				http.Error(w, "no", 403)
				return
			}
			entered <- struct{}{}
			<-release
			outcome <- s.EnterCode(id, "ZZZZ-ZZZZ").Outcome
		})
	})
	h.s.joinWait = 300 * time.Millisecond
	h.start()
	code, _ := NewCode()
	h.pairingPhone("iphone", code, time.Now().Add(CodeTTL))
	h.waitState(control.PhoneListening)
	go func() {
		if resp, err := h.client(false).Do(req("GET", "/", "")); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	before, err := os.ReadFile(h.store.path(PairingFile))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if err := h.s.Close(); !errors.Is(err, ErrCloseTimeout) || time.Since(at) != h.s.joinWait {
		t.Fatalf("Close after %v: %v", time.Since(at), err)
	}
	if running, err := h.store.DaemonRunning(); err != nil || !running {
		t.Fatalf("daemon.lock released with a handler still running (%v %v)", running, err)
	}
	let()
	if o := <-outcome; o != web.PairFailed {
		t.Fatalf("a try after Close: %v", o)
	}
	after, _ := os.ReadFile(h.store.path(PairingFile))
	if !bytes.Equal(before, after) {
		t.Fatal("the pairing file was written after Close")
	}
}

func testCloseJoined(t *testing.T) {
	release := make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	defer let() // or a failure leaves the handler for good
	entered := make(chan struct{}, 1)
	h := memHarness(t, func(s *Server) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			entered <- struct{}{}
			<-release
		})
	})
	h.s.joinWait = hang
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	go func() {
		if resp, err := h.client(false).Do(req("GET", "/", "")); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	var heldAtEnd atomic.Bool
	h.s.afterClose = func() {
		running, _ := h.store.DaemonRunning()
		heldAtEnd.Store(running)
	}
	closed := make(chan error, 1)
	go func() { closed <- h.s.Close() }()
	// Everything else is over, and the handler still runs.
	unanswered(t, closed, "with the handler still running")
	at := time.Now()
	let()
	err := <-closed
	if d := time.Since(at); err != nil || d > 5*time.Millisecond { // join looks every 5ms
		t.Fatalf("Close %v after the handler returned: %v", d, err)
	}
	if !heldAtEnd.Load() {
		t.Fatal("daemon.lock free before the join ended")
	}
	waitLockFree(t, h.store)
}

func testCloseEveryCaller(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	gate := make(chan struct{})
	var hookOver atomic.Bool
	let := sync.OnceFunc(func() { close(gate) })
	defer let() // or a failure leaves every Close waiting
	inHook := make(chan struct{})
	h.s.afterClose = func() {
		close(inHook)
		<-gate
		hookOver.Store(true)
	}
	first := make(chan struct{})
	go func() { h.s.Close(); close(first) }()
	<-inHook
	second := make(chan bool, 1)
	go func() { h.s.Close(); second <- hookOver.Load() }()
	p := testpark.Wait(t, second, "sync.Mutex.Lock", "phone.(*Server).Close(")
	// A control call refused meanwhile lets no one go.
	if err := h.s.Reset("iphone"); !errors.Is(err, errClosing) {
		t.Fatalf("a control call while closing: %v", err)
	}
	testpark.Still(t, p, second)
	let()
	<-first
	if !<-second {
		t.Fatal("the second Close returned before the first was over")
	}
	waitLockFree(t, h.store)
}

// T4: a panic inside a locked section, or before an admission hands its
// connection over, leaves no lock held and no socket open: the listener
// closes, its sockets with it, and daemon.lock can be taken again.
func TestPanicCleanup(t *testing.T) {
	for _, where := range []string{"sweep", "renew", "reconcile", "apply", "admit", "register"} {
		t.Run(where, func(t *testing.T) {
			h := newHarness(t, nil)
			h.s.renewBelow = h.s.lease // every sweep renews
			var armed atomic.Bool
			h.s.inject = func(at string) {
				if at == where && armed.CompareAndSwap(true, false) {
					panic("injected at " + at)
				}
			}
			h.start()
			h.pairPhone("iphone", token)
			h.waitState(control.PhoneListening)
			open, err := h.dialTLS()
			if err != nil {
				t.Fatal(err)
			}
			defer open.Close()
			// Registered, not just pending: the client's handshake ends
			// before the server's, and an injection armed while open is
			// still pending fires on open's own registration.
			deadline := time.Now().Add(hang)
			for p, c := h.counts(); p != 0 || c != 1; p, c = h.counts() {
				if time.Now().After(deadline) {
					t.Fatalf("%d pending and %d connections", p, c)
				}
				time.Sleep(5 * time.Millisecond)
			}
			armed.Store(true)
			var fresh net.Conn
			switch where {
			case "apply":
				snap := h.update(func(f *File) error { return nil })
				if err := h.s.Reload(snap.Generation, snap.Hash); err == nil {
					t.Fatal("a reload that panicked was acknowledged")
				}
			case "admit", "register":
				nc, err := net.Dial("tcp", h.addr())
				if err != nil {
					t.Fatal(err)
				}
				defer nc.Close()
				tc := tls.Client(nc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain, NextProtos: []string{"http/1.1"}})
				tc.SetDeadline(time.Now().Add(hang))
				tc.Handshake()
				fresh = tc
			}
			waitGone(t, open)
			if fresh != nil {
				waitGone(t, fresh)
			}
			waitLockFree(t, h.store)
			if armed.Load() {
				t.Fatal("the injection point never ran")
			}
		})
	}
}

// T5: places are taken before whois, in all and per source address, so
// one source at its bound with slow lookups neither runs more lookups nor
// delays a paired phone from another address.
func TestSourceBoundBeforeWhois(t *testing.T) {
	h := newHarness(t, nil)
	h.s.maxPerNode = 4
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	stranger := netip.MustParseAddr("127.0.0.2")
	var now, peak, ended atomic.Int32
	hold := make(chan struct{})
	defer close(hold)
	h.api.SetWhois(func(ctx context.Context, a netip.AddrPort) (tailscale.WhoIs, error) {
		if a.Addr() != stranger {
			return tailscaletest.WhoIsFor(phoneNode, ourUser, a.Addr()), nil
		}
		n := now.Add(1)
		defer now.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		select {
		case <-hold:
		case <-ctx.Done():
		}
		ended.Add(1)
		return tailscale.WhoIs{}, tailscale.ErrNoMatch
	})
	d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IP(stranger.AsSlice())}}
	var strangers []net.Conn
	defer func() {
		for _, c := range strangers {
			c.Close()
		}
	}()
	for range 40 {
		c, err := d.Dial("tcp", h.addr())
		if err != nil {
			t.Skipf("can't dial from %s here: %v", stranger, err)
		}
		strangers = append(strangers, c)
	}
	waitFor(t, "the source's lookups, at its bound", func() bool { return now.Load() == 4 })
	tc, err := h.dialTLS()
	if err != nil {
		t.Fatalf("the phone, beside a source at its bound: %v", err)
	}
	tc.Close()
	if n := ended.Load(); n != 0 {
		t.Fatalf("the phone was admitted only once %d of another source's lookups had ended", n)
	}
	// Accepted in order, so all 40 were counted before the phone was.
	if p := peak.Load(); p > 4 {
		t.Fatalf("%d lookups at once for one source, bound 4", p)
	}
}

// lockedBuffer is a log output tests read while the server writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func captureLog(t *testing.T) *lockedBuffer {
	buf := &lockedBuffer{}
	prev := log.Writer()
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return buf
}

func waitLog(t *testing.T, buf *lockedBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(hang)
	for !strings.Contains(buf.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q in the log:\n%s", want, buf)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// T6: nothing a peer sent reaches the log: not a ClientHello's ALPN list
// (which crypto/tls quotes in its error), not a bad HTTP/2 preface (which
// net/http quotes in what it hands ErrorLog).
func TestNoPeerBytesLogged(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.pairPhone("iphone", token)
	h.waitState(control.PhoneListening)
	buf := captureLog(t)
	const marker = "MARKERq7z"

	nc, err := net.Dial("tcp", h.addr())
	if err != nil {
		t.Fatal(err)
	}
	tc := tls.Client(nc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain, NextProtos: []string{"x-" + marker + "-alpn"}})
	tc.SetDeadline(time.Now().Add(hang))
	if tc.Handshake() == nil {
		t.Fatal("an unknown protocol was accepted")
	}
	tc.Close()
	waitLog(t, buf, "phone iphone: from 127.0.0.1: the handshake failed")

	nc, err = net.Dial("tcp", h.addr())
	if err != nil {
		t.Fatal(err)
	}
	tc = tls.Client(nc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain, NextProtos: []string{"h2"}})
	tc.SetDeadline(time.Now().Add(hang))
	if err := tc.Handshake(); err != nil || tc.ConnectionState().NegotiatedProtocol != "h2" {
		t.Fatalf("%v %q", err, tc.ConnectionState().NegotiatedProtocol)
	}
	tc.Write([]byte(marker + "-preface-not-the-h2-one\r\n\r\n"))
	io.Copy(io.Discard, tc)
	tc.Close()
	waitLog(t, buf, "an HTTP/2 protocol error")

	if strings.Contains(buf.String(), marker) {
		t.Fatalf("the peer's bytes reached the log:\n%s", buf)
	}
}

// recordingCache counts the session tickets a client is given.
type recordingCache struct {
	tls.ClientSessionCache
	puts atomic.Int32
}

func (c *recordingCache) Put(key string, cs *tls.ClientSessionState) {
	if cs != nil {
		c.puts.Add(1)
	}
	c.ClientSessionCache.Put(key, cs)
}

// T9: no session tickets: two connections sharing a client cache, the
// first carrying a request (so post-handshake messages are read), give
// the client no ticket and the second a full handshake. With tickets on,
// the same fixture sees them.
func TestNoSessionTickets(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on: the fixture sees tickets"}[on], func(t *testing.T) {
			h := newHarness(t, nil)
			h.s.tickets = on
			h.start()
			h.pairPhone("iphone", token)
			h.waitState(control.PhoneListening)
			cache := &recordingCache{ClientSessionCache: tls.NewLRUClientSessionCache(4)}
			dial := func() (*tls.Conn, error) {
				nc, err := net.Dial("tcp", h.addr())
				if err != nil {
					return nil, err
				}
				tc := tls.Client(nc, &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain, NextProtos: []string{"http/1.1"}, ClientSessionCache: cache})
				tc.SetDeadline(time.Now().Add(hang))
				return tc, tc.Handshake()
			}
			first, err := dial()
			if err != nil {
				t.Fatal(err)
			}
			first.Write([]byte("GET / HTTP/1.1\r\nHost: " + hostPort + "\r\nSec-Fetch-Site: none\r\n\r\n"))
			resp, err := http.ReadResponse(bufio.NewReader(first), nil)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			first.Close()
			if on {
				if cache.puts.Load() == 0 {
					t.Fatal("tickets on, and the fixture saw none")
				}
				return
			}
			if n := cache.puts.Load(); n != 0 {
				t.Fatalf("%d session tickets sent", n)
			}
			second, err := dial()
			if err != nil {
				t.Fatal(err)
			}
			defer second.Close()
			if second.ConnectionState().DidResume {
				t.Fatal("resumed")
			}
		})
	}
}
