package phone

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/tailscale/tailscaletest"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/web"
)

// Invented names only: this is a public repository.
const (
	domain     = "host.tailnet-example.ts.net"
	serverNode = "nSERVER1CNTRL"
	phoneNode  = "nPHONE1CNTRL"
	otherNode  = "nOTHER1CNTRL"
	ourUser    = int64(4242424242)
	port       = 7321
	hostPort   = "host.tailnet-example.ts.net:7321"
)

var loop = netip.MustParseAddr("127.0.0.1")

type harness struct {
	t     *testing.T
	s     *Server
	api   *tailscaletest.Fake
	ca    *tailscaletest.CA
	store Store
	net   *testmem.Net // nil: real sockets

	mu    sync.Mutex
	conns []*testmem.Watched // each dialed on net, oldest first
}

// hang is how long a test waits for what must happen: a guard against a
// hang, never what is measured. A lease whose timer mustn't be what closes
// a connection is longer.
const hang = 30 * time.Second

// newHarness is a phone Server on loopback (the fake's "tailnet"
// address; every connection comes from 127.0.0.1, which the fake's whois
// says is the phone's node), with the consent recorded, a certificate
// valid for 30 days, short timings, and h serving admitted requests (nil:
// web's PhoneHandler on a server with no accounts). It doesn't start.
func newHarness(t *testing.T, h func(*Server) http.Handler) *harness {
	t.Helper()
	return newHarnessOn(t, nil, h)
}

// memHarness is newHarness on a network in memory, for a synctest bubble:
// leases, sweeps and write timeouts end exactly when they say, and take no
// real time.
func memHarness(t *testing.T, h func(*Server) http.Handler) *harness {
	t.Helper()
	return newHarnessOn(t, testmem.New(), h)
}

func newHarnessOn(t *testing.T, n *testmem.Net, h func(*Server) http.Handler) *harness {
	t.Helper()
	listen := net.Listen
	if n != nil {
		listen = n.Listen
		// A bubble starts in 2000, a time phones.json refuses.
		time.Sleep(time.Until(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)))
	}
	api := tailscaletest.New(tailscale.Self{StableID: serverNode, UserID: ourUser, TailscaleIPs: []netip.Addr{loop}})
	api.SetDomains(domain)
	api.AddNode("nodekey:phone", loop, tailscaletest.WhoIsFor(phoneNode, ourUser, loop), tailscale.PeerStatus{HostName: "iphone", OS: "iOS", UserID: ourUser})
	ca := tailscaletest.NewCA()
	api.SetCert(ca.For(30 * 24 * time.Hour))
	ws, err := web.New(nil, "pneu.localhost:7317", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if h == nil {
		h = func(s *Server) http.Handler { return ws.PhoneHandler(s) }
	}
	store := Store{Dir: Dir(t.TempDir())}
	s := New(Config{API: api, Port: port, Store: store, Handler: h, Refuse: ws.PhoneError})
	s.reconcile = 50 * time.Millisecond
	s.sweep = 50 * time.Millisecond
	s.closeWait = hang
	// Longer than hang, or a connection they closed would pass for one the
	// listener did.
	s.hs.ReadHeaderTimeout, s.hs.ReadTimeout, s.hs.IdleTimeout = time.Hour, time.Hour, time.Hour
	// The port is the phone port in Host; the socket is whatever is free.
	s.listen = func(network, addr string) (net.Listener, error) {
		host, _, _ := net.SplitHostPort(addr)
		return listen(network, net.JoinHostPort(host, "0"))
	}
	hs := &harness{t: t, s: s, api: api, ca: ca, store: store, net: n}
	hs.update(func(f *File) error {
		f.Consent = &Consent{Domain: domain, At: time.Now().UTC().Truncate(time.Second)}
		return nil
	})
	return hs
}

func (h *harness) start() {
	h.t.Helper()
	if err := h.s.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { finish(h.t, h.s) })
}

// finish closes s and waits for the end of everything it started, which
// Close itself gives up on at its bound when a test has stalled something:
// a control call admitted before Close still writes its file once let go,
// so nothing may remove the state directory sooner. The stall has to be
// released by then (a cleanup registered after start runs before it).
func finish(t *testing.T, s *Server) {
	t.Helper()
	s.Close()
	ended := make(chan struct{})
	go func() {
		<-s.closeWork
		s.wg.Wait()
		s.nwg.Wait()
		close(ended)
	}()
	deadline := time.Now().Add(30 * time.Second)
	select {
	case <-ended:
	case <-time.After(time.Until(deadline)):
		t.Error("the server's goroutines never ended")
	}
	if !s.join(deadline) {
		t.Error("an admission, a control call or a connection never ended")
	}
}

// update writes the next generation, as the CLI does.
func (h *harness) update(modify func(f *File) error) Snapshot {
	h.t.Helper()
	l, err := h.store.Lock(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	defer l.Unlock()
	snap, err := l.Update(modify)
	if err != nil {
		h.t.Fatal(err)
	}
	return snap
}

// reload is update and phones-reload, failing the test on no ack.
func (h *harness) reload(modify func(f *File) error) Snapshot {
	h.t.Helper()
	snap := h.update(modify)
	if err := h.s.Reload(snap.Generation, snap.Hash); err != nil {
		h.t.Fatal(err)
	}
	return snap
}

func added() time.Time { return time.Now().UTC().Truncate(time.Second).Add(-time.Hour) }

// pairPhone writes phoneNode as paired with token's session.
func (h *harness) pairPhone(name, token string) Snapshot {
	return h.reload(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: name, Node: phoneNode, State: Paired, Session: SHA(token), Added: added()})
		return nil
	})
}

// pairingPhone writes phoneNode as being paired with code.
func (h *harness) pairingPhone(name, code string, expires time.Time) Snapshot {
	return h.reload(func(f *File) error {
		f.Phones = append(f.Phones, Record{Name: name, Node: phoneNode, State: Pairing, Code: CodeHash(name, phoneNode, code),
			Expires: expires.UTC().Truncate(time.Second), Added: added()})
		return nil
	})
}

// waitState waits for the listener's state.
func (h *harness) waitState(want string) {
	h.t.Helper()
	deadline := time.Now().Add(hang)
	for {
		st, d := h.s.State()
		listening := h.addr() != ""
		if st == want && listening == (want == control.PhoneListening) && (d == domain) == (want == control.PhoneListening) {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("state %s (listening %v), want %s", st, listening, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// addr is the one listener's host:port, "" when none.
func (h *harness) addr() string {
	h.s.mu.Lock()
	defer h.s.mu.Unlock()
	for _, bl := range h.s.lns {
		return bl.host
	}
	return ""
}

func (h *harness) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if h.net == nil {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	nc, err := h.net.Dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	w := testmem.Watch(nc)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.conns = append(h.conns, w)
	return w, nil
}

// last is the connection dialed last on net.
func (h *harness) last() *testmem.Watched {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[len(h.conns)-1]
}

// closedAt fails the test unless the server closes c, at want exactly
// (nothing in a bubble takes time but what waits on its clock). Something
// must be reading c.
func closedAt(t *testing.T, c *testmem.Watched, want time.Time, what string) {
	t.Helper()
	select {
	case <-c.Ended():
	case <-time.After(time.Until(want) + hang):
		t.Fatalf("%s: the connection is still open", what)
	}
	if at, err := c.End(); err != io.EOF || !at.Equal(want) {
		t.Fatalf("%s: the connection ended with %v, %v from when the server should have closed it", what, err, at.Sub(want))
	}
}

// goneAt is closedAt for a connection only the test reads, and on which
// the server sends nothing first.
func goneAt(t *testing.T, c net.Conn, w *testmem.Watched, want time.Time, what string) {
	t.Helper()
	waitGone(t, c)
	closedAt(t, w, want, what)
}

// noneLeft fails the test, in a bubble, unless every connection has finished
// (its handlers returned) by at, the instant they were closed.
func (h *harness) noneLeft(at time.Time, what string) {
	h.t.Helper()
	synctest.Wait()
	if p, c := h.counts(); p != 0 || c != 0 || !time.Now().Equal(at) {
		h.t.Fatalf("%s: %d pending and %d registered, %v after they were closed", what, p, c, time.Since(at))
	}
}

// unanswered fails the test if a call has answered: with a while gone by
// in the bubble, and nothing in it left to do.
func unanswered[T any](t *testing.T, answer <-chan T, when string) {
	t.Helper()
	time.Sleep(time.Second)
	synctest.Wait()
	select {
	case v := <-answer:
		t.Fatalf("answered (%v) %s", v, when)
	default:
	}
}

// client is a browser on the phone: it trusts the test CA, names the
// domain in SNI and Host, and dials the listener.
func (h *harness) client(http2 bool) *http.Client {
	addr := h.addr()
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: h.ca.Pool(), ServerName: domain},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return h.dial(ctx, network, addr)
		},
		ForceAttemptHTTP2: http2,
	}
	if !http2 {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	h.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// req is a same-origin request as Safari sends one.
func req(method, path, body string, mods ...func(*http.Request)) *http.Request {
	r, _ := http.NewRequest(method, "https://"+hostPort+path, strings.NewReader(body))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if method == "POST" {
		r.Header.Set("Origin", "https://"+hostPort)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, m := range mods {
		m(r)
	}
	return r
}

func nav(r *http.Request) {
	r.Header.Set("Sec-Fetch-Site", "none")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
}

func do(t *testing.T, c *http.Client, r *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := c.Do(r)
	if err != nil {
		t.Fatalf("%s %s: %v", r.Method, r.URL.Path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// countingConn counts the bytes the server sends.
type countingConn struct {
	net.Conn
	mu sync.Mutex
	n  int
}

func (c *countingConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.mu.Lock()
	c.n += n
	c.mu.Unlock()
	return n, err
}

func (c *countingConn) read() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}
