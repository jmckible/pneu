package imgproxy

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
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jmckible/pneu/internal/unsub"
)

var (
	pngBytes  = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 100)...)
	jpegBytes = append([]byte("\xff\xd8\xff\xe0"), make([]byte, 100)...)
	gifBytes  = append([]byte("GIF89a"), make([]byte, 100)...)
	webpBytes = append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), make([]byte, 100)...)
	svgBytes  = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	htmlBytes = []byte(`<html><body>hello</body></html>`)
)

// public is the test server's address: loopback, which only the test's
// address policy allows.
var public = netip.MustParseAddr("127.0.0.1")

// env is an httptest TLS server whose certificate names example.com and
// *.example.com, reached through a dialer that moves only the port of
// 127.0.0.1:443 and refuses every other address. Nothing reaches a real
// host: a name resolves to the test's answers, never through DNS.
type env struct {
	t   *testing.T
	srv *httptest.Server
	f   *Fetcher

	mu      sync.Mutex
	to      string                    // where the dial to 127.0.0.1:443 goes
	rcvbuf  int                       // the dialled socket's receive buffer, when set
	answers map[string][]netip.Addr   // a host's answer, every lookup
	next    map[string][][]netip.Addr // a host's answers, one a lookup, before answers
	queried []string
	dialed  []string
	conns   []*trackConn
	reqs    []*http.Request
	now     time.Time

	hits atomic.Int32
}

func newEnv(t *testing.T, h http.HandlerFunc) *env {
	e := &env{t: t, answers: map[string][]netip.Addr{}, next: map[string][][]netip.Addr{},
		now: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)}
	e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		e.mu.Lock()
		e.reqs = append(e.reqs, r.Clone(context.Background()))
		e.mu.Unlock()
		h(w, r)
	}))
	e.to = e.srv.Listener.Addr().String()
	// Closing the connections first ends a handler held on a gate when a
	// test fails before opening it: Close waits for every handler.
	t.Cleanup(func() { e.srv.CloseClientConnections(); e.srv.Close() })
	e.f = e.fetcher(shipped(t), Limits{})
	return e
}

// gate is a channel handlers wait on (held), and its opener, which the
// test's cleanup also runs.
func gate(t *testing.T) (chan struct{}, func()) {
	ch := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(open)
	return ch, open
}

// held waits for ch, or reports false once the request is gone.
func held(r *http.Request, ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-r.Context().Done():
		return false
	}
}

// trackConn is a dialled socket that records whether it was closed.
type trackConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *trackConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func (e *env) fetcher(tab *Table, l Limits) *Fetcher {
	f := New(tab, l)
	f.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.queried = append(e.queried, host)
		if q := e.next[strings.ToLower(host)]; len(q) > 0 {
			e.next[strings.ToLower(host)] = q[1:]
			return q[0], nil
		}
		if a, ok := e.answers[strings.ToLower(host)]; ok {
			if a == nil {
				return nil, errors.New("no such host")
			}
			return a, nil
		}
		return []netip.Addr{public}, nil
	}
	f.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		e.mu.Lock()
		e.dialed = append(e.dialed, network+" "+addr)
		to, rcvbuf := e.to, e.rcvbuf
		e.mu.Unlock()
		if network != "tcp4" || addr != "127.0.0.1:443" {
			return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("test dialer: unexpected address")}
		}
		// Only the port moves: httptest can't listen on 443.
		var d net.Dialer
		if rcvbuf > 0 {
			d.Control = func(_, _ string, rc syscall.RawConn) error {
				var err error
				rc.Control(func(fd uintptr) { err = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, rcvbuf) })
				return err
			}
		}
		c, err := d.DialContext(ctx, "tcp4", to)
		if err != nil {
			return nil, err
		}
		tc := &trackConn{Conn: c}
		e.mu.Lock()
		e.conns = append(e.conns, tc)
		e.mu.Unlock()
		return tc, nil
	}
	f.allowed = func(a netip.Addr) bool { return a == public || unsub.PublicIPv4(a) }
	f.tls = e.srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	f.now = func() time.Time {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.now
	}
	return f
}

func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *env) counts() (queries, dials int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.queried), len(e.dialed)
}

func (e *env) fetch(raw string) Result {
	return e.f.Fetch(context.Background(), "work", NewMessageBudget(0, 0), raw)
}

func (e *env) waitHits(n int32) {
	e.t.Helper()
	e.waitFor(func() bool { return e.hits.Load() >= n }, "hits")
}

func (e *env) waitFor(cond func() bool, what string) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			e.t.Fatalf("waited for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// waiting is how many fetches hold or wait for host's slots.
func (e *env) waiting(host string) int {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	if hs := e.f.hosts[host]; hs != nil {
		return hs.users
	}
	return 0
}

// spentIn reads a window under the fetcher's lock.
func (e *env) spentIn(w *window) (int, int64) {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	return w.reqs, w.bytes
}

// windows are the account's window and the overall one, as they are.
func (e *env) windows(account string) (*window, *window) {
	e.f.mu.Lock()
	defer e.f.mu.Unlock()
	return e.f.accounts[account], e.f.all
}

func (e *env) queriesFor(host string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, q := range e.queried {
		if q == host {
			n++
		}
	}
	return n
}

// rawTLS answers on a loopback listener of its own, with the env's
// certificate, in place of httptest's server: serve runs on each
// connection after its handshake. The env's dial goes there.
func (e *env) rawTLS(serve func(*tls.Conn)) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { ln.Close() })
	cfg := e.srv.TLS.Clone()
	e.mu.Lock()
	e.to = ln.Addr().String()
	e.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				tc := tls.Server(c, cfg)
				tc.SetDeadline(time.Now().Add(5 * time.Second))
				if tc.Handshake() == nil {
					serve(tc)
				}
			}()
		}
	}()
}

// readHead reads a request's head off c.
func readHead(c io.Reader) bool {
	br := bufio.NewReader(c)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return false
		}
		if line == "\r\n" {
			return true
		}
	}
}

func image(typ string, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", typ)
		w.Write(body)
	}
}

// routes serves by path; anything else is a 404.
func routes(m map[string]http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h, ok := m[r.URL.Path]; ok {
			h(w, r)
			return
		}
		http.NotFound(w, r)
	}
}

func redirectTo(code int, loc string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", loc)
		w.WriteHeader(code)
	}
}

// heldImage answers a PNG with no declared length once ch opens, and says
// nothing before: no header, so nothing is reserved while it waits.
func heldImage(ch chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if held(r, ch) {
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes)
			w.(http.Flusher).Flush()
		}
	}
}

// heldBody sends a PNG's header at once and its body, no length
// declared, once ch opens: the reader reserves and waits.
func heldBody(ch chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		if held(r, ch) {
			w.Write(pngBytes)
		}
	}
}

func TestContractRefusedBeforeDNS(t *testing.T) {
	e := newEnv(t, image("image/png", pngBytes))
	long := "https://example.com/" + strings.Repeat("a", maxURLBytes-len("https://example.com/")+1)
	// Short as sent by the sender, over the limit as Go writes it.
	spaces := "https://example.com/" + strings.Repeat(" ", 700)
	cases := map[string]string{
		spaces:                                  CatRefusedAddress,
		"https://a@example.com/x":               CatRefusedAddress,
		"https://93.184.216.34/x":               CatRefusedAddress,
		"https://127.1/x":                       CatRefusedAddress,
		"https://2130706433/x":                  CatRefusedAddress,
		"https://0x7f.1/x":                      CatRefusedAddress,
		"https://[::1]/x":                       CatRefusedAddress,
		"https://exa%6dple.com/x":               CatRefusedAddress,
		"http://example.com/x":                  CatRefusedAddress,
		"//example.com/x":                       CatRefusedAddress,
		"javascript:alert(1)":                   CatRefusedAddress,
		"":                                      CatRefusedAddress,
		long:                                    CatRefusedAddress,
		"https://example.com:8443/x":            CatRefusedPort,
		"HTTPS://example.com:80/x":              CatRefusedPort,
		"https://mltrk.io/p.gif":                CatRefusedListed,
		"https://a.b.mltrk.io/p.gif":            CatRefusedListed,
		"https://T.SIDEKICKOPEN12.COM./p":       CatRefusedListed,
		"https://open.convertkit-mail3.com/o":   CatRefusedListed,
		"https://u1.ct.sendgrid.net/wf/open":    CatRefusedListed,
		"https://us1.list-manage.com/track/o":   CatRefusedListed,
		"https://mailchi.mp/x":                  CatRefusedListed,
		"https://link.mail.beehiiv.com/o/x.gif": CatRefusedListed,
	}
	m := NewMessageBudget(0, 0)
	for raw, want := range cases {
		if got := e.f.Check(raw); got != want {
			t.Errorf("Check %q: %q, want %q", raw, got, want)
		}
		if got := e.f.Fetch(context.Background(), "work", m, raw); got.Cat != want || got.Body != nil {
			t.Errorf("Fetch %q: %q, want %q", raw, got.Cat, want)
		}
	}
	if q, d := e.counts(); q != 0 || d != 0 || e.hits.Load() != 0 {
		t.Errorf("%d queries, %d dials, %d requests for refused URLs", q, d, e.hits.Load())
	}
	// A refusal spends nothing.
	if u, b := m.Used(); u != 0 || b != 0 {
		t.Errorf("refusals spent %d URLs, %d bytes", u, b)
	}
	// Labels serve content; the limit is inclusive; :443 is the port.
	for _, raw := range []string{"https://www.amazon.com/logo.png", "https://substackcdn.com/x.png", "https://example.com:443/x",
		long[:maxURLBytes], "https://notmltrk.io/x"} {
		if got := e.f.Check(raw); got != CatOK {
			t.Errorf("Check %q: %q", raw, got)
		}
	}
}

func TestNoTable(t *testing.T) {
	e := newEnv(t, image("image/png", pngBytes))
	tab, err := ParseTable([]byte("Pneu.trackers =\n{}\n;\n"))
	if tab != nil || err == nil {
		t.Fatal("an empty table parsed")
	}
	e.f = e.fetcher(tab, Limits{})
	if c := e.f.Check("https://example.com/x.png"); c != CatNoTable {
		t.Errorf("Check: %q", c)
	}
	if r := e.fetch("https://example.com/x.png"); r.Cat != CatNoTable {
		t.Errorf("Fetch: %q", r.Cat)
	}
	if q, _ := e.counts(); q != 0 {
		t.Errorf("%d queries", q)
	}
	// A table ParseTable didn't make is none.
	e.f = e.fetcher(&Table{}, Limits{})
	if c := e.f.Check("https://mltrk.io/p.gif"); c != CatNoTable {
		t.Errorf("zero Table, Check: %q", c)
	}
	if r := e.fetch("https://example.com/x.png"); r.Cat != CatNoTable {
		t.Errorf("zero Table, Fetch: %q", r.Cat)
	}
	if q, _ := e.counts(); q != 0 {
		t.Errorf("%d queries", q)
	}
	// The fetcher keeps its own copy: overwriting the caller's table later
	// changes nothing.
	tab = shipped(t)
	f := New(tab, Limits{})
	*tab = Table{}
	if c := f.Check("https://mltrk.io/p.gif"); c != CatRefusedListed {
		t.Errorf("overwritten table, Check: %q", c)
	}
}

func TestAddresses(t *testing.T) {
	e := newEnv(t, image("image/png", pngBytes))
	for name, answers := range map[string][]netip.Addr{
		"one private among public": {public, netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("10.0.0.1")},
		"private first":            {netip.MustParseAddr("192.168.1.1"), public},
		"other loopback":           {netip.MustParseAddr("127.0.0.2")},
		"metadata":                 {netip.MustParseAddr("169.254.169.254")},
		"tailnet":                  {netip.MustParseAddr("100.100.1.1")},
		"mapped private":           {netip.MustParseAddr("::ffff:10.0.0.1")},
		"ipv6":                     {netip.MustParseAddr("2606:4700::1111")},
		"public and ipv6":          {public, netip.MustParseAddr("2606:4700::1111")},
	} {
		e.answers["example.com"] = answers
		if r := e.fetch("https://example.com/x.png"); r.Cat != CatRefusedAddress {
			t.Errorf("%s: %q", name, r.Cat)
		}
	}
	if _, d := e.counts(); d != 0 {
		t.Errorf("%d dials to refused answers", d)
	}

	e.answers["example.com"] = nil
	if r := e.fetch("https://example.com/x.png"); r.Cat != CatDNS {
		t.Errorf("dns error: %q", r.Cat)
	}
	e.answers["example.com"] = []netip.Addr{}
	if r := e.fetch("https://example.com/x.png"); r.Cat != CatDNS {
		t.Errorf("no answers: %q", r.Cat)
	}

	// The dial goes to the first answer, pinned, and nowhere else.
	e.mu.Lock()
	e.dialed = nil
	e.mu.Unlock()
	e.answers["example.com"] = []netip.Addr{public, netip.MustParseAddr("1.1.1.1")}
	if r := e.fetch("https://example.com/x.png"); r.Cat != CatOK {
		t.Errorf("pinned: %q", r.Cat)
	}
	e.answers["example.com"] = []netip.Addr{netip.MustParseAddr("1.1.1.1"), public}
	if r := e.fetch("https://example.com/x.png"); r.Cat == CatOK {
		t.Error("dialled past the first answer")
	}
	e.mu.Lock()
	if want := []string{"tcp4 127.0.0.1:443", "tcp4 1.1.1.1:443"}; !slices.Equal(e.dialed, want) {
		t.Errorf("dialed %v", e.dialed)
	}
	e.mu.Unlock()

	delete(e.answers, "example.com")
	// The certificate names *.example.com, not this host.
	if r := e.fetch("https://example.net/x.png"); r.Cat != CatTLS {
		t.Errorf("wrong name: %q", r.Cat)
	}
	// The system roots don't hold the test certificate.
	e.f.tls = &tls.Config{}
	if r := e.fetch("https://example.com/x.png"); r.Cat != CatTLS {
		t.Errorf("untrusted: %q", r.Cat)
	}
}

func TestRequestHeaders(t *testing.T) {
	e := newEnv(t, image("image/png", pngBytes))
	if r := e.fetch("https://img.example.com/a/b.png?w=1#frag"); r.Cat != CatOK {
		t.Fatalf("%q", r.Cat)
	}
	r := e.reqs[0]
	if r.Method != "GET" || r.Host != "img.example.com" || r.URL.RequestURI() != "/a/b.png?w=1" || r.ProtoMajor != 1 {
		t.Errorf("request %s %s %s %s", r.Method, r.Host, r.URL.RequestURI(), r.Proto)
	}
	if r.TLS == nil || r.TLS.ServerName != "img.example.com" || r.TLS.NegotiatedProtocol != "http/1.1" {
		t.Errorf("TLS %+v", r.TLS)
	}
	var names []string
	for k := range r.Header {
		names = append(names, k)
	}
	slices.Sort(names)
	// Connection: close is the transport's, from req.Close.
	if !slices.Equal(names, []string{"Accept", "Connection", "User-Agent"}) {
		t.Errorf("headers %v", r.Header)
	}
	if r.Header.Get("User-Agent") != UserAgent || r.Header.Get("Accept") != "image/webp,image/png,image/jpeg,image/gif" ||
		r.Header.Get("Connection") != "close" {
		t.Errorf("headers %v", r.Header)
	}
}

func TestTypes(t *testing.T) {
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/png":       image("image/png", pngBytes),
		"/jpeg":      image("image/jpeg", jpegBytes),
		"/gif":       image("image/gif", gifBytes),
		"/webp":      image("image/webp", webpBytes),
		"/params":    image(`IMAGE/PNG; charset="x"`, pngBytes),
		"/badparams": image("image/png; =", pngBytes),
		"/identity": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "identity")
			image("image/png", pngBytes)(w, r)
		},
	}))
	for path, want := range map[string][2]any{
		"/png": {"image/png", pngBytes}, "/jpeg": {"image/jpeg", jpegBytes}, "/gif": {"image/gif", gifBytes},
		"/webp": {"image/webp", webpBytes}, "/params": {"image/png", pngBytes}, "/badparams": {"image/png", pngBytes},
		"/identity": {"image/png", pngBytes},
	} {
		r := e.fetch("https://example.com" + path)
		if r.Cat != CatOK || r.Type != want[0] || !bytes.Equal(r.Body, want[1].([]byte)) {
			t.Errorf("%s: %q %q %d bytes", path, r.Cat, r.Type, len(r.Body))
		}
	}
}

func TestAnswersRefused(t *testing.T) {
	big := bytes.Repeat([]byte{0}, MaxImageBytes+1)
	copy(big, pngBytes)
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/206": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Range", "bytes 0-107/1000")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(pngBytes)
		},
		"/range": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Range", "bytes 0-107/108")
			image("image/png", pngBytes)(w, r)
		},
		"/204": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) },
		"/304": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) },
		"/500": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"/gzip": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			image("image/png", pngBytes)(w, r)
		},
		"/wrong-header": image("image/gif", pngBytes),
		"/svg-as-png":   image("image/png", svgBytes),
		"/html-as-png":  image("image/png", htmlBytes),
		"/svg":          image("image/svg+xml", svgBytes),
		"/svg-in-png":   image("image/png", append(append([]byte{}, svgBytes...), pngBytes...)),
		"/no-type":      func(w http.ResponseWriter, r *http.Request) { w.Header()["Content-Type"] = nil; w.Write(pngBytes) },
		"/two-types": func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Content-Type"] = []string{"image/png", "image/png"}
			w.Write(pngBytes)
		},
		"/empty": image("image/png", nil),
		"/jpg":   image("image/jpg", jpegBytes),
		"/big-honest": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
			image("image/png", big)(w, r)
		},
		"/big-chunked": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			for i := 0; i < len(big); i += 1 << 20 {
				w.Write(big[i:min(i+1<<20, len(big))])
				w.(http.Flusher).Flush()
			}
		},
	}))
	for path, want := range map[string]string{
		"/206": CatPartial, "/range": CatPartial, "/204": "http-2xx", "/304": "http-3xx", "/404": "http-4xx", "/500": "http-5xx",
		"/gzip": CatEncoding, "/wrong-header": CatType, "/svg-as-png": CatType, "/html-as-png": CatType, "/svg": CatType,
		"/svg-in-png": CatType, "/no-type": CatType, "/two-types": CatType, "/empty": CatType, "/jpg": CatType,
		"/big-honest": CatSize, "/big-chunked": CatSize,
	} {
		if r := e.fetch("https://example.com" + path); r.Cat != want || r.Body != nil || r.Type != "" {
			t.Errorf("%s: %q, want %q", path, r.Cat, want)
		}
	}
	// An honest length is refused before reading; the stream is cut at the
	// cap plus one.
	m := NewMessageBudget(0, 0)
	e.f.Fetch(context.Background(), "work", m, "https://example.com/big-honest")
	if _, b := m.Used(); b != 0 {
		t.Errorf("honest length read %d bytes", b)
	}
	m = NewMessageBudget(0, 0)
	e.f.Fetch(context.Background(), "work", m, "https://example.com/big-chunked")
	if _, b := m.Used(); b != MaxImageBytes+1 {
		t.Errorf("chunked spent %d bytes", b)
	}
}

func TestRedirects(t *testing.T) {
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/png":    image("image/png", pngBytes),
		"/dir/a":  redirectTo(302, "b?x=1"),
		"/dir/b":  image("image/png", pngBytes),
		"/301":    redirectTo(301, "/png"),
		"/302":    redirectTo(302, "/png"),
		"/303":    redirectTo(303, "/png"),
		"/307":    redirectTo(307, "/png"),
		"/308":    redirectTo(308, "/png"),
		"/cdn":    redirectTo(302, "https://cdn.example.com/png"),
		"/scheme": redirectTo(302, "//cdn.example.com/png"),
		"/lan":    redirectTo(302, "https://lan.example.com/png"),
		"/listed": redirectTo(302, "https://pixel.watch/o.gif"),
		"/redir":  redirectTo(302, "https://click.list-manage.com/x"),
		"/http":   redirectTo(302, "http://example.com/png"),
		"/port":   redirectTo(302, "https://example.com:8443/png"),
		"/ip":     redirectTo(302, "https://127.0.0.1/png"),
		"/long":   redirectTo(302, "/"+strings.Repeat("a", maxURLBytes)),
		"/none":   func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(302) },
		"/empty":  redirectTo(302, ""),
		"/frag":   redirectTo(302, "#x"),
		"/two": func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Location"] = []string{"/png", "/png"}
			w.WriteHeader(302)
		},
		"/c0": redirectTo(302, "/c1"), "/c1": redirectTo(302, "/c2"), "/c2": redirectTo(302, "/c3"), "/c3": image("image/png", pngBytes),
		"/d0": redirectTo(302, "/d1"), "/d1": redirectTo(302, "/d2"), "/d2": redirectTo(302, "/d3"), "/d3": redirectTo(302, "/d4"),
		"/d4":   image("image/png", pngBytes),
		"/flip": redirectTo(302, "/png"),
	}))
	e.answers["lan.example.com"] = []netip.Addr{netip.MustParseAddr("192.168.1.10")}
	ex, cdn, pin := "example.com", "cdn.example.com", "tcp4 127.0.0.1:443"
	type want struct {
		cat   string
		hits  int32
		path  string   // the last request's
		hosts []string // every lookup, in order
		dials []string // nil: one to the pinned answer per request
	}
	cases := map[string]want{
		"/dir/a":  {CatOK, 2, "/dir/b?x=1", []string{ex, ex}, nil},
		"/301":    {CatOK, 2, "/png", []string{ex, ex}, nil},
		"/302":    {CatOK, 2, "/png", []string{ex, ex}, nil},
		"/303":    {CatOK, 2, "/png", []string{ex, ex}, nil},
		"/307":    {CatOK, 2, "/png", []string{ex, ex}, nil},
		"/308":    {CatOK, 2, "/png", []string{ex, ex}, nil},
		"/cdn":    {CatOK, 2, "/png", []string{ex, cdn}, nil},
		"/scheme": {CatOK, 2, "/png", []string{ex, cdn}, nil},
		"/lan":    {CatRefusedAddress, 1, "/lan", []string{ex, "lan.example.com"}, nil},
		"/listed": {CatRefusedListed, 1, "/listed", []string{ex}, nil},
		"/redir":  {CatRefusedListed, 1, "/redir", []string{ex}, nil},
		"/http":   {CatRefusedAddress, 1, "/http", []string{ex}, nil},
		"/port":   {CatRefusedPort, 1, "/port", []string{ex}, nil},
		"/ip":     {CatRefusedAddress, 1, "/ip", []string{ex}, nil},
		"/long":   {CatRefusedAddress, 1, "/long", []string{ex}, nil},
		"/none":   {CatRedirect, 1, "/none", []string{ex}, nil},
		"/empty":  {CatRedirect, 1, "/empty", []string{ex}, nil},
		"/frag":   {CatRedirect, 1, "/frag", []string{ex}, nil},
		"/two":    {CatRedirect, 1, "/two", []string{ex}, nil},
		"/c0":     {CatOK, 4, "/c3", []string{ex, ex, ex, ex}, nil},
		"/d0":     {CatRedirect, 4, "/d3", []string{ex, ex, ex, ex}, nil},
		// The answer changes between lookups: one lookup a hop, and each
		// hop dials its own answer.
		"https://flip.example.com/flip": {CatConnect, 1, "/flip", []string{"flip.example.com", "flip.example.com"},
			[]string{pin, "tcp4 1.1.1.1:443"}},
	}
	for path, w := range cases {
		e.hits.Store(0)
		e.mu.Lock()
		e.reqs, e.queried, e.dialed = nil, nil, nil
		e.next["flip.example.com"] = [][]netip.Addr{{public}, {netip.MustParseAddr("1.1.1.1")}}
		e.mu.Unlock()
		raw := path
		if !strings.HasPrefix(raw, "https://") {
			raw = "https://example.com" + path
		}
		r := e.fetch(raw)
		if r.Cat != w.cat || e.hits.Load() != w.hits {
			t.Errorf("%s: %q after %d requests, want %q after %d", path, r.Cat, e.hits.Load(), w.cat, w.hits)
			continue
		}
		e.mu.Lock()
		if last := e.reqs[len(e.reqs)-1]; last.URL.RequestURI() != w.path {
			t.Errorf("%s: last request %s", path, last.URL.RequestURI())
		}
		if !slices.Equal(e.queried, w.hosts) {
			t.Errorf("%s: resolved %v, want %v", path, e.queried, w.hosts)
		}
		dials := w.dials
		if dials == nil {
			dials = slices.Repeat([]string{pin}, int(w.hits))
		}
		if !slices.Equal(e.dialed, dials) {
			t.Errorf("%s: dialed %v, want %v", path, e.dialed, dials)
		}
		// Each request's TLS named the host it went to.
		for _, q := range e.reqs {
			if q.TLS == nil || q.TLS.ServerName != q.Host {
				t.Errorf("%s: SNI for %s: %+v", path, q.Host, q.TLS)
			}
		}
		if path == "/cdn" && (e.reqs[0].TLS.ServerName != ex || e.reqs[1].TLS.ServerName != cdn) {
			t.Errorf("/cdn: SNI %s then %s", e.reqs[0].TLS.ServerName, e.reqs[1].TLS.ServerName)
		}
		e.mu.Unlock()
	}
}

func TestDeadline(t *testing.T) {
	defer func(d time.Duration) { fetchWait = d }(fetchWait)
	fetchWait = 300 * time.Millisecond
	release, _ := gate(t)
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes[:20])
		w.(http.Flusher).Flush()
		held(r, release)
	})
	start := time.Now()
	if r := e.fetch("https://example.com/stall"); r.Cat != CatTimeout {
		t.Errorf("stalled body: %q", r.Cat)
	}
	if d := time.Since(start); d > fetchWait+time.Second {
		t.Errorf("took %v", d)
	}
}

// TestDeadlineOverChain: one deadline over every hop, though each hop
// alone is well inside it.
func TestDeadlineOverChain(t *testing.T) {
	defer func(d time.Duration) { fetchWait = d }(fetchWait)
	fetchWait = 500 * time.Millisecond
	slow := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(200 * time.Millisecond):
				next(w, r)
			case <-r.Context().Done():
			}
		}
	}
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/s0": slow(redirectTo(302, "/s1")), "/s1": slow(redirectTo(302, "/s2")),
		"/s2": slow(redirectTo(302, "/s3")), "/s3": slow(image("image/png", pngBytes)),
	}))
	start := time.Now()
	if r := e.fetch("https://example.com/s0"); r.Cat != CatTimeout {
		t.Errorf("chain past the deadline: %q", r.Cat)
	}
	if d := time.Since(start); d > fetchWait+time.Second {
		t.Errorf("took %v", d)
	}
	if n := e.hits.Load(); n < 2 || n > 3 {
		t.Errorf("%d requests", n)
	}
}

func TestMessageBudget(t *testing.T) {
	png := int64(len(pngBytes))
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/png":  image("image/png", pngBytes),
		"/html": image("image/png", htmlBytes),
		"/redir": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/png")
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(302)
			w.Write(bytes.Repeat([]byte("x"), 1000))
		},
		"/chunked": func(w http.ResponseWriter, r *http.Request) {
			image("image/png", pngBytes)(w, r)
			w.(http.Flusher).Flush()
		},
	}))
	ctx := context.Background()
	used := func(m *MessageBudget, urls int, b int64, what string) {
		t.Helper()
		if u, n := m.Used(); u != urls || n != b {
			t.Errorf("%s: used %d URLs %d bytes, want %d and %d", what, u, n, urls, b)
		}
	}

	m := NewMessageBudget(MaxURLs-1, 0)
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatOK {
		t.Fatalf("60th: %q", r.Cat)
	}
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatBudget {
		t.Errorf("61st: %q", r.Cat)
	}
	used(m, MaxURLs, png, "60 URLs")
	if e.hits.Load() != 1 {
		t.Errorf("%d requests", e.hits.Load())
	}

	// Failures spend: a 404 a URL, a wrong type its bytes. A redirect's hop
	// spends no URL of the message, and its body is never read.
	m = NewMessageBudget(0, 0)
	e.f.Fetch(ctx, "work", m, "https://example.com/missing")
	e.f.Fetch(ctx, "work", m, "https://example.com/html")
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/redir"); r.Cat != CatOK {
		t.Errorf("redirect with a body: %q", r.Cat)
	}
	used(m, 3, int64(len(htmlBytes))+png, "failures")

	// A known length past what is left is refused unread.
	m = NewMessageBudget(0, MaxMessageBytes-50)
	hits := e.hits.Load()
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatBudget || e.hits.Load() != hits+1 {
		t.Errorf("over the message's bytes: %q", r.Cat)
	}
	used(m, 1, MaxMessageBytes-50, "known length")
	// An unknown one is cut where the budget ends, and not a byte past it.
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/chunked"); r.Cat != CatBudget {
		t.Errorf("chunked over the message's bytes: %q", r.Cat)
	}
	used(m, 2, MaxMessageBytes, "unknown length")
	hits = e.hits.Load()
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatBudget || e.hits.Load() != hits {
		t.Errorf("spent message: %q", r.Cat)
	}
	used(m, 2, MaxMessageBytes, "spent")

	// A declared length that is exactly what is left is enough.
	m = NewMessageBudget(0, MaxMessageBytes-png)
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatOK {
		t.Errorf("exact fit: %q", r.Cat)
	}
	used(m, 1, MaxMessageBytes, "exact fit")
	// Without one, reaching the end of the budget is past it: the body may
	// have ended there, but only another byte would say so.
	m = NewMessageBudget(0, MaxMessageBytes-png)
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/chunked"); r.Cat != CatBudget {
		t.Errorf("exact fit, no length: %q", r.Cat)
	}
	used(m, 1, MaxMessageBytes, "exact fit, no length")

	if r := e.f.Fetch(ctx, "work", nil, "https://example.com/png"); r.Cat != CatBudget {
		t.Errorf("nil budget: %q", r.Cat)
	}
}

// TestMeterExactFit: with no declared length, a body that takes the last
// byte of a budget is errBudget whether the reader says EOF with those
// bytes or after them, and the budget stops exactly at its ceiling. One
// that ends short of it is a body.
func TestMeterExactFit(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 512)
	for name, c := range map[string]struct {
		r    io.Reader
		size int64
		want error
	}{
		"with EOF": {iotest.DataErrReader(bytes.NewReader(body)), 512, errBudget},
		"then EOF": {bytes.NewReader(body), 512, errBudget},
		"short":    {iotest.DataErrReader(bytes.NewReader(body[:511])), 511, io.EOF},
	} {
		t.Run(name, func(t *testing.T) {
			f := New(shipped(t), Limits{})
			m := NewMessageBudget(0, MaxMessageBytes-512)
			mt := &meter{f: f, account: "work", m: m, r: c.r, left: -1}
			p := make([]byte, 512)
			var got int64
			var err error
			for err == nil {
				var k int
				k, err = mt.Read(p)
				got += int64(k)
			}
			if err != c.want || got != c.size {
				t.Errorf("read %d bytes, %v; want %d, %v", got, err, c.size, c.want)
			}
			if _, b := m.Used(); b != MaxMessageBytes-512+c.size {
				t.Errorf("used %d bytes, want %d", b, MaxMessageBytes-512+c.size)
			}
		})
	}
}

// TestConcurrentReaders: readers sharing one nearly spent message budget
// together never spend past it.
func TestConcurrentReaders(t *testing.T) {
	release, open := gate(t)
	e := newEnv(t, heldImage(release))
	m := NewMessageBudget(0, MaxMessageBytes-150)
	results := make(chan string, 4)
	for _, h := range []string{"a", "b", "c", "d"} {
		go func() {
			results <- e.f.Fetch(context.Background(), "work", m, "https://"+h+".example.com/held").Cat
		}()
	}
	e.waitHits(4)
	open()
	ok := 0
	for range 4 {
		switch c := <-results; c {
		case CatOK:
			ok++
		case CatBudget:
		default:
			t.Errorf("reader: %q", c)
		}
	}
	// Never past the ceiling. A reader that finds the last bytes reserved
	// by another is refused, and the other may give some back, so less can
	// be spent; never less than the image that came whole.
	if u, b := m.Used(); ok > 1 || u != 4 || b > MaxMessageBytes || b < MaxMessageBytes-150+int64(ok*len(pngBytes)) {
		t.Errorf("%d images, used %d URLs %d bytes", ok, u, b)
	}
}

// TestAdmission: a fetch is admitted once it holds its slots, just before
// DNS, so what was spent while it waited counts.
func TestAdmission(t *testing.T) {
	slow, openSlow := gate(t)
	body, openBody := gate(t)
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/slow": heldImage(slow),
		"/held": heldImage(body),
		"/png":  image("image/png", pngBytes),
	}))
	ctx := context.Background()
	png := int64(len(pngBytes))

	// A spent message starts no hourly window.
	if r := e.f.Fetch(ctx, "work", NewMessageBudget(MaxURLs, 0), "https://example.com/png"); r.Cat != CatBudget {
		t.Errorf("spent: %q", r.Cat)
	}
	if a, all := e.windows("work"); a != nil || all != nil {
		t.Error("a refusal started a window")
	}

	// One fetch holds a slot of b and another its second; a third, on the
	// same message, waits. The second spends the message's last bytes, and
	// the third is refused once it has a slot, before DNS.
	m := NewMessageBudget(0, MaxMessageBytes-png)
	filler := make(chan string, 1)
	go func() { filler <- e.fetch("https://b.example.com/slow").Cat }()
	e.waitHits(1)
	second := make(chan string, 1)
	go func() { second <- e.f.Fetch(ctx, "work", m, "https://b.example.com/held").Cat }()
	e.waitHits(2)
	third := make(chan string, 1)
	go func() { third <- e.f.Fetch(ctx, "work", m, "https://b.example.com/png").Cat }()
	e.waitFor(func() bool { return e.waiting("b.example.com") == 3 }, "the third to wait")
	openBody()
	if c := <-second; c != CatBudget {
		t.Errorf("second: %q", c)
	}
	if c := <-third; c != CatBudget {
		t.Errorf("third: %q", c)
	}
	if n := e.queriesFor("b.example.com"); n != 2 {
		t.Errorf("%d lookups of b", n)
	}
	if u, b := m.Used(); u != 1 || b != MaxMessageBytes {
		t.Errorf("used %d URLs %d bytes", u, b)
	}
	openSlow()
	if c := <-filler; c != CatOK {
		t.Errorf("filler: %q", c)
	}

}

// TestRedirectAdmission: a redirect's hop waits for b while another fetch
// spends the message; the hop is refused, with no lookup and no request.
func TestRedirectAdmission(t *testing.T) {
	slow, openSlow := gate(t)
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/slow": heldImage(slow),
		"/png":  image("image/png", pngBytes),
		"/to-b": redirectTo(302, "https://b.example.com/png"),
	}))
	ctx := context.Background()
	png := int64(len(pngBytes))
	m := NewMessageBudget(0, MaxMessageBytes-png)
	fillers := make(chan string, 2)
	for range 2 {
		go func() { fillers <- e.fetch("https://b.example.com/slow").Cat }()
	}
	e.waitHits(2)
	redirected := make(chan string, 1)
	go func() { redirected <- e.f.Fetch(ctx, "work", m, "https://a.example.com/to-b").Cat }()
	e.waitFor(func() bool { return e.waiting("b.example.com") == 3 }, "the redirect to wait")
	if r := e.f.Fetch(ctx, "work", m, "https://c.example.com/png"); r.Cat != CatOK {
		t.Errorf("spender: %q", r.Cat)
	}
	openSlow()
	if c := <-redirected; c != CatBudget {
		t.Errorf("redirect: %q", c)
	}
	for range 2 {
		if c := <-fillers; c != CatOK {
			t.Errorf("filler: %q", c)
		}
	}
	if n := e.queriesFor("b.example.com"); n != 2 || e.hits.Load() != 4 {
		t.Errorf("%d lookups of b, %d requests", n, e.hits.Load())
	}
	e.mu.Lock()
	for _, q := range e.reqs {
		if q.Host == "b.example.com" && q.URL.Path == "/png" {
			t.Error("the redirect's hop was requested")
		}
	}
	e.mu.Unlock()
}

// TestRedirectSpentBeforeWait: a redirect whose hourly requests are spent
// is refused before it waits for its next host's slot, with no lookup.
func TestRedirectSpentBeforeWait(t *testing.T) {
	slow, _ := gate(t)
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/slow": heldImage(slow),
		"/to-b": redirectTo(302, "https://b.example.com/png"),
	}))
	e.f = e.fetcher(shipped(t), Limits{AccountRequests: 1})
	ctx := context.Background()
	for _, acct := range []string{"f1", "f2"} {
		go e.f.Fetch(ctx, acct, NewMessageBudget(0, 0), "https://b.example.com/slow")
	}
	e.waitHits(2)
	start := time.Now()
	if r := e.f.Fetch(ctx, "work", NewMessageBudget(0, 0), "https://a.example.com/to-b"); r.Cat != CatBudget {
		t.Errorf("redirect: %q", r.Cat)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
	if n := e.queriesFor("b.example.com"); n != 2 {
		t.Errorf("%d lookups of b", n)
	}
}

func TestHourlyRequests(t *testing.T) {
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/png":   image("image/png", pngBytes),
		"/redir": redirectTo(302, "/png"),
	}))
	e.f = e.fetcher(shipped(t), Limits{AccountRequests: 3, Requests: 4})
	ctx := context.Background()
	get := func(account, path string) string {
		return e.f.Fetch(ctx, account, NewMessageBudget(0, 0), "https://example.com"+path).Cat
	}
	// A redirect spends a request per hop, a 404 one too.
	if get("work", "/redir") != CatOK || get("work", "/missing") != "http-4xx" {
		t.Fatal("first three")
	}
	hits := e.hits.Load()
	if c := get("work", "/png"); c != CatBudget || e.hits.Load() != hits {
		t.Errorf("account past its ceiling: %q", c)
	}
	if c := get("personal", "/png"); c != CatOK {
		t.Errorf("other account: %q", c)
	}
	if c := get("personal", "/png"); c != CatBudget {
		t.Errorf("past the overall ceiling: %q", c)
	}
	// A redirect whose second hop is past the ceiling.
	e.advance(time.Hour)
	if get("work", "/png") != CatOK || get("work", "/png") != CatOK {
		t.Fatal("after the hour")
	}
	if c := get("work", "/redir"); c != CatBudget || e.hits.Load() != hits+4 {
		t.Errorf("hop past the ceiling: %q, %d requests", c, e.hits.Load()-hits)
	}
	e.advance(59 * time.Minute)
	if c := get("work", "/png"); c != CatBudget {
		t.Errorf("inside the hour: %q", c)
	}
	e.advance(time.Minute)
	if c := get("work", "/png"); c != CatOK {
		t.Errorf("window rolled: %q", c)
	}
}

func TestHourlyBytes(t *testing.T) {
	n := int64(len(pngBytes))
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/png":  image("image/png", pngBytes),
		"/html": image("image/png", htmlBytes),
	}))
	e.f = e.fetcher(shipped(t), Limits{AccountBytes: 2*n + int64(len(htmlBytes)), Bytes: 4*n + int64(len(htmlBytes))})
	ctx := context.Background()
	get := func(account, path string) string {
		return e.f.Fetch(ctx, account, NewMessageBudget(0, 0), "https://example.com"+path).Cat
	}
	// The failed fetch's bytes count.
	if get("work", "/html") != CatType || get("work", "/png") != CatOK || get("work", "/png") != CatOK {
		t.Fatal("first three")
	}
	if c := get("work", "/png"); c != CatBudget {
		t.Errorf("account's bytes: %q", c)
	}
	if get("personal", "/png") != CatOK || get("personal", "/png") != CatOK {
		t.Fatal("personal")
	}
	if c := get("personal", "/png"); c != CatBudget {
		t.Errorf("overall bytes: %q", c)
	}
	e.advance(time.Hour)
	if c := get("work", "/png"); c != CatOK {
		t.Errorf("window rolled: %q", c)
	}
}

func TestConcurrency(t *testing.T) {
	release, open := gate(t)
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/slow": heldImage(release),
		"/png":  image("image/png", pngBytes),
		"/to-b": redirectTo(302, "https://b.example.com/png"),
	}))
	ctx := context.Background()
	var wg sync.WaitGroup
	results := make(chan string, 16)
	start := func(raw string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- e.f.Fetch(ctx, "work", NewMessageBudget(0, 0), raw).Cat
		}()
	}

	// Two a host: the third waits, holding one of the four overall slots.
	for range 3 {
		start("https://b.example.com/slow")
	}
	e.waitHits(2)
	time.Sleep(100 * time.Millisecond)
	if n := e.hits.Load(); n != 2 {
		t.Fatalf("%d requests to one host at once", n)
	}
	// Another host still has the fourth.
	if r := e.fetch("https://c.example.com/png"); r.Cat != CatOK {
		t.Errorf("other host: %q", r.Cat)
	}
	// A redirect onto the busy host waits for it, without holding a slot
	// of its first host, and finishes once the host frees one.
	start("https://a.example.com/to-b")
	e.waitHits(4)
	e.waitFor(func() bool { return e.waiting("b.example.com") == 4 }, "the redirect to wait for b")
	if n := e.waiting("a.example.com"); n != 0 {
		t.Errorf("the redirect holds a's slot while it waits: %d", n)
	}
	// Four overall: with all four taken, a fifth gives up when its caller does.
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	if r := e.f.Fetch(short, "work", NewMessageBudget(0, 0), "https://d.example.com/png"); r.Cat != CatBusy {
		t.Errorf("fifth: %q", r.Cat)
	}
	cancel()
	if n := e.hits.Load(); n != 4 {
		t.Errorf("%d requests", n)
	}
	open()
	wg.Wait()
	close(results)
	for c := range results {
		if c != CatOK {
			t.Errorf("after release: %q", c)
		}
	}
	e.f.mu.Lock()
	if len(e.f.hosts) != 0 {
		t.Errorf("host slots left: %d", len(e.f.hosts))
	}
	e.f.mu.Unlock()
}

func TestConcurrencyOverall(t *testing.T) {
	release, open := gate(t)
	e := newEnv(t, heldImage(release))
	var wg sync.WaitGroup
	results := make(chan string, 4)
	for _, h := range []string{"a", "b", "c", "d"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- e.fetch("https://" + h + ".example.com/slow").Cat
		}()
	}
	e.waitHits(4)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	// Giving up on a slot spends nothing.
	m := NewMessageBudget(3, 1000)
	if r := e.f.Fetch(ctx, "work", m, "https://e.example.com/slow"); r.Cat != CatBusy {
		t.Errorf("fifth host: %q", r.Cat)
	}
	if u, b := m.Used(); u != 3 || b != 1000 {
		t.Errorf("busy spent: %d URLs %d bytes", u, b)
	}
	if n := e.hits.Load(); n != 4 {
		t.Errorf("%d requests at once", n)
	}
	open()
	wg.Wait()
	close(results)
	for c := range results {
		if c != CatOK {
			t.Errorf("after release: %q", c)
		}
	}
}

// TestHourlyRefunds: a read that reserved in one hour and finishes in
// the next gives back what it didn't use to the hour that lent it, so the
// new hour's spending stands. The account's and the overall window start
// half an hour apart.
func TestHourlyRefunds(t *testing.T) {
	first, openFirst := gate(t)
	second, openSecond := gate(t)
	png := int64(len(pngBytes))
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/png":    image("image/png", pngBytes),
		"/first":  heldBody(first),
		"/second": heldBody(second),
	}))
	ctx := context.Background()
	get := func(path string) string {
		return e.f.Fetch(ctx, "work", NewMessageBudget(0, 0), "https://example.com"+path).Cat
	}
	start := func(path string) chan string {
		c := make(chan string, 1)
		go func() { c <- get(path) }()
		return c
	}
	// 9:00: another account starts the overall window.
	if c := e.f.Fetch(ctx, "personal", NewMessageBudget(0, 0), "https://example.com/png").Cat; c != CatOK {
		t.Fatalf("personal: %q", c)
	}
	// 9:30: work's window starts, and a read reserves and waits.
	e.advance(30 * time.Minute)
	a := start("/first")
	e.waitFor(func() bool {
		w, _ := e.windows("work")
		if w == nil {
			return false
		}
		_, b := e.spentIn(w)
		return b > 0
	}, "the read to reserve")
	acct, oldAll := e.windows("work")
	// 10:05: the overall window has rolled, work's hasn't.
	e.advance(35 * time.Minute)
	if c := get("/png"); c != CatOK {
		t.Fatalf("10:05: %q", c)
	}
	openFirst()
	if c := <-a; c != CatOK {
		t.Fatalf("held read: %q", c)
	}
	w, all := e.windows("work")
	if w != acct || all == oldAll {
		t.Fatal("windows didn't roll as staggered")
	}
	if r, b := e.spentIn(all); r != 1 || b != png {
		t.Errorf("new overall window: %d requests %d bytes, want 1 and %d", r, b, png)
	}
	if r, b := e.spentIn(acct); r != 2 || b != 2*png {
		t.Errorf("work's window: %d requests %d bytes, want 2 and %d", r, b, 2*png)
	}
	if r, b := e.spentIn(oldAll); r != 2 || b != 2*png {
		t.Errorf("old overall window: %d requests %d bytes, want 2 and %d", r, b, 2*png)
	}

	// 10:20: a read reserves in work's 9:30 window and the 10:05 one; at
	// 10:35 work's rolls and the overall doesn't.
	e.advance(15 * time.Minute)
	c := start("/second")
	e.waitFor(func() bool { _, b := e.spentIn(acct); return b > 2*png }, "the second read to reserve")
	e.advance(15 * time.Minute)
	if c := get("/png"); c != CatOK {
		t.Fatalf("10:35: %q", c)
	}
	openSecond()
	if r := <-c; r != CatOK {
		t.Fatalf("second held read: %q", r)
	}
	w, all2 := e.windows("work")
	if w == acct || all2 != all {
		t.Fatal("windows didn't roll as staggered")
	}
	if r, b := e.spentIn(w); r != 1 || b != png {
		t.Errorf("new work window: %d requests %d bytes, want 1 and %d", r, b, png)
	}
	if r, b := e.spentIn(acct); r != 3 || b != 3*png {
		t.Errorf("old work window: %d requests %d bytes, want 3 and %d", r, b, 3*png)
	}
	if r, b := e.spentIn(all); r != 3 || b != 3*png {
		t.Errorf("overall window: %d requests %d bytes, want 3 and %d", r, b, 3*png)
	}
}

func TestTrailers(t *testing.T) {
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/declared": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Trailer", "Content-Range")
			w.Write(pngBytes)
			w.(http.Flusher).Flush()
			w.Header().Set("Content-Range", "bytes 0-107/1000")
		},
		"/undeclared": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes)
			w.(http.Flusher).Flush()
			w.Header().Set(http.TrailerPrefix+"Content-Type", "text/html")
		},
		"/none": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes)
			w.(http.Flusher).Flush()
		},
		"/redirect": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://example.com/png")
			w.Header().Set("Trailer", "Content-Range")
			w.WriteHeader(302)
			w.Write([]byte("moved"))
			w.(http.Flusher).Flush()
			w.Header().Set("Content-Range", "bytes 0-107/1000")
		},
		"/png": image("image/png", pngBytes),
	}))
	for path, want := range map[string]string{"/declared": CatProtocol, "/undeclared": CatProtocol, "/none": CatOK, "/redirect": CatProtocol} {
		if r := e.fetch("https://example.com" + path); r.Cat != want {
			t.Errorf("%s: %q, want %q", path, r.Cat, want)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, q := range e.reqs {
		if q.URL.Path == "/png" {
			t.Error("a redirect declaring trailers was followed")
		}
	}
}

// TestHopClosed: an answer refused unread, its body long, chunked and
// with no Connection: close, isn't drained: the fetch closes the socket
// before it returns, and the server gets out no more than the sockets'
// buffers hold, far below the 256 KiB Go's transport would drain.
func TestHopClosed(t *testing.T) {
	for name, c := range map[string]struct{ head, cat string }{
		"redirect": {"HTTP/1.1 302 Found\r\nLocation: https://pixel.watch/o.gif\r\n", CatRefusedListed},
		"refused":  {"HTTP/1.1 404 Not Found\r\nContent-Type: image/png\r\n", "http-4xx"},
		"type":     {"HTTP/1.1 200 OK\r\nContent-Type: image/png\r\nContent-Encoding: gzip\r\n", CatEncoding},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.rcvbuf = 4096
			wrote := make(chan int, 1)
			chunk := []byte("1000\r\n" + strings.Repeat("a", 4096) + "\r\n")
			e.rawTLS(func(tc *tls.Conn) {
				tc.NetConn().(*net.TCPConn).SetWriteBuffer(4096)
				if !readHead(tc) {
					wrote <- -1
					return
				}
				if _, err := io.WriteString(tc, c.head+"Transfer-Encoding: chunked\r\n\r\n"); err != nil {
					wrote <- -1
					return
				}
				n := 0
				for n < 4<<20 {
					k, err := tc.Write(chunk)
					n += k
					if err != nil {
						break
					}
				}
				wrote <- n
			})
			if r := e.fetch("https://example.com/x"); r.Cat != c.cat {
				t.Errorf("%q, want %q", r.Cat, c.cat)
			}
			e.mu.Lock()
			for _, conn := range e.conns {
				if !conn.closed.Load() {
					t.Error("a socket open after Fetch returned")
				}
			}
			e.mu.Unlock()
			select {
			case n := <-wrote:
				if n < 0 || n > 64<<10 {
					t.Errorf("server wrote %d bytes after the head", n)
				}
			case <-time.After(5 * time.Second):
				t.Error("the server is still writing")
			}
		})
	}
}

// TestUnsolicitedNotLogged: bytes a server sends before any request never
// reach the standard logger, which Go's transport would hand them to,
// quoted. The one test that touches the global logger: not parallel.
func TestUnsolicitedNotLogged(t *testing.T) {
	var buf syncBuffer
	defer func(w io.Writer, flags int) { log.SetOutput(w); log.SetFlags(flags) }(log.Writer(), log.Flags())
	log.SetOutput(&buf)
	e := newEnv(t, nil)
	e.rawTLS(func(tc *tls.Conn) {
		io.WriteString(tc, "unsolicited secret.example.com\r\n\r\n")
		io.Copy(io.Discard, tc)
	})
	for range 20 {
		if r := e.fetch("https://example.com/x"); r.Cat != CatProtocol {
			t.Errorf("%q", r.Cat)
		}
	}
	if s := buf.String(); s != "" {
		t.Errorf("logged: %s", s)
	}
}

// TestHopConnWaitsForWrite is the property the test above can only
// sample, the transport's race being narrow: what the server sends first
// is read only once the request is being written.
func TestHopConnWaitsForWrite(t *testing.T) {
	e := newEnv(t, nil)
	early := make(chan struct{}, 2)
	e.rawTLS(func(tc *tls.Conn) {
		if _, err := io.WriteString(tc, "early"); err == nil {
			early <- struct{}{}
		}
		io.Copy(io.Discard, tc)
	})
	within := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("waited for %s", what)
		}
	}
	// connect returns once the server has sent its early bytes, so a read
	// that didn't wait for a write would find them.
	connect := func() *hopConn {
		t.Helper()
		c, err := e.f.connect(context.Background(), "example.com", "127.0.0.1:443")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		within(early, "the server's early bytes")
		return c
	}
	read := func(c *hopConn) (<-chan struct{}, chan error) {
		started, done := make(chan struct{}), make(chan error, 1)
		go func() {
			b := make([]byte, 5)
			close(started)
			_, err := io.ReadFull(c, b)
			if err == nil && string(b) != "early" {
				err = errors.New("read " + string(b))
			}
			done <- err
		}()
		return started, done
	}
	ended := func(done chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("the read never ended")
			return nil
		}
	}
	c := connect()
	started, done := read(c)
	within(started, "the reader")
	// No signal says the reader is blocked rather than not yet reading:
	// it has this long to read what it mustn't.
	select {
	case err := <-done:
		t.Fatalf("read before any write: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	c.Write([]byte("GET"))
	if err := ended(done); err != nil {
		t.Error(err)
	}
	// Closed before any write, a read ends without reading.
	c = connect()
	started, done = read(c)
	within(started, "the reader")
	c.Close()
	if err := ended(done); !errors.Is(err, net.ErrClosed) {
		t.Errorf("read after close: %v", err)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestCancelConnect: the caller's cancellation ends a fetch in its dial
// and in its TLS handshake, which the fetch runs itself under its own
// context, and leaves no slot taken. It cancels only once the fetch is in
// the stage.
func TestCancelConnect(t *testing.T) {
	clean := func(e *env) {
		t.Helper()
		if n := len(e.f.global); n != 0 {
			t.Errorf("%d overall slots taken", n)
		}
		e.f.mu.Lock()
		if n := len(e.f.hosts); n != 0 {
			t.Errorf("%d hosts in the map", n)
		}
		e.f.mu.Unlock()
	}
	fetch := func(e *env, entered <-chan struct{}) string {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		res := make(chan string, 1)
		go func() { res <- e.f.Fetch(ctx, "work", NewMessageBudget(0, 0), "https://example.com/x.png").Cat }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the fetch never reached the stage")
		}
		cancel()
		select {
		case c := <-res:
			return c
		case <-time.After(2 * time.Second):
			t.Fatal("the fetch outlived its cancellation")
			return ""
		}
	}

	e := newEnv(t, image("image/png", pngBytes))
	dialing := make(chan struct{}, 1)
	e.f.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		dialing <- struct{}{}
		<-ctx.Done()
		return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
	}
	if c := fetch(e, dialing); c != CatTimeout {
		t.Errorf("dial: %q", c)
	}
	clean(e)

	// A server that accepts and never answers the handshake.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	hello, gone := make(chan struct{}, 1), make(chan struct{})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		// A TLS record's header: the ClientHello has begun.
		if _, err := io.ReadFull(c, make([]byte, 5)); err == nil {
			hello <- struct{}{}
		}
		io.Copy(io.Discard, c)
		close(gone)
	}()
	e = newEnv(t, image("image/png", pngBytes))
	e.to = ln.Addr().String()
	if c := fetch(e, hello); c != CatTimeout {
		t.Errorf("handshake: %q", c)
	}
	clean(e)
	select {
	case <-gone:
	case <-time.After(2 * time.Second):
		t.Error("the socket outlived the fetch")
	}
}

func TestControlPublic(t *testing.T) {
	for _, c := range []struct {
		network, addr string
		ok            bool
	}{
		{"tcp4", "1.1.1.1:443", true},
		{"tcp4", "93.184.216.34:443", true},
		{"tcp4", "127.0.0.1:443", false},
		{"tcp4", "10.0.0.1:443", false},
		{"tcp4", "169.254.169.254:443", false},
		{"tcp4", "100.100.1.1:443", false},
		{"tcp4", "1.1.1.1:80", false},
		{"tcp4", "1.1.1.1:8443", false},
		{"tcp6", "[2606:4700::1111]:443", false},
		{"tcp4", "[::ffff:10.0.0.1]:443", false},
		{"tcp", "1.1.1.1:443", false},
		{"tcp4", "example.com:443", false},
		{"tcp4", "", false},
	} {
		if err := controlPublic(c.network, c.addr, nil); (err == nil) != c.ok {
			t.Errorf("%s %s: %v", c.network, c.addr, err)
		}
	}
	// The production dialer runs it.
	f := New(nil, Limits{})
	if f.allowed == nil || f.dial == nil || f.tls != nil {
		t.Fatal("production fetcher")
	}
	if _, err := f.dial(context.Background(), "tcp4", "127.0.0.1:443"); err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Errorf("production dial to loopback: %v", err)
	}
}

func TestLimitsDefaults(t *testing.T) {
	if got := New(nil, Limits{}).limits; got != DefaultLimits() {
		t.Errorf("zero limits: %+v", got)
	}
	if got := New(nil, Limits{Requests: 7}).limits; got.Requests != 7 || got.AccountRequests != 2000 ||
		got.AccountBytes != 512<<20 || got.Bytes != 1<<30 {
		t.Errorf("one field: %+v", got)
	}
}
