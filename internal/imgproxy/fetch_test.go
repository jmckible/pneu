package imgproxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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
	answers map[string][]netip.Addr
	queried []string
	dialed  []string
	reqs    []*http.Request
	now     time.Time

	hits atomic.Int32
}

func newEnv(t *testing.T, h http.HandlerFunc) *env {
	e := &env{t: t, answers: map[string][]netip.Addr{}, now: time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)}
	e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		e.mu.Lock()
		e.reqs = append(e.reqs, r.Clone(context.Background()))
		e.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(e.srv.Close)
	e.f = e.fetcher(shipped(t), Limits{})
	return e
}

func (e *env) fetcher(tab *Table, l Limits) *Fetcher {
	f := New(tab, l)
	f.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.queried = append(e.queried, host)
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
		e.mu.Unlock()
		if network != "tcp4" || addr != "127.0.0.1:443" {
			return nil, errors.New("test dialer: unexpected address")
		}
		// Only the port moves: httptest can't listen on 443.
		var d net.Dialer
		return d.DialContext(ctx, "tcp4", e.srv.Listener.Addr().String())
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
	deadline := time.Now().Add(5 * time.Second)
	for e.hits.Load() < n {
		if time.Now().After(deadline) {
			e.t.Fatalf("%d hits, waited for %d", e.hits.Load(), n)
		}
		time.Sleep(5 * time.Millisecond)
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

func TestContractRefusedBeforeDNS(t *testing.T) {
	e := newEnv(t, image("image/png", pngBytes))
	long := "https://example.com/" + strings.Repeat("a", maxURLBytes-len("https://example.com/")+1)
	cases := map[string]string{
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
	var names []string
	for k := range r.Header {
		names = append(names, k)
	}
	slices.Sort(names)
	// Connection: close is the transport's, from DisableKeepAlives.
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
		"/two": func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Location"] = []string{"/png", "/png"}
			w.WriteHeader(302)
		},
		"/c0": redirectTo(302, "/c1"), "/c1": redirectTo(302, "/c2"), "/c2": redirectTo(302, "/c3"), "/c3": image("image/png", pngBytes),
		"/d0": redirectTo(302, "/d1"), "/d1": redirectTo(302, "/d2"), "/d2": redirectTo(302, "/d3"), "/d3": redirectTo(302, "/d4"),
		"/d4": image("image/png", pngBytes),
	}))
	e.answers["lan.example.com"] = []netip.Addr{netip.MustParseAddr("192.168.1.10")}
	type want struct {
		cat   string
		hits  int32
		path  string // the last request's
		hosts []string
	}
	for path, w := range map[string]want{
		"/dir/a":  {CatOK, 2, "/dir/b?x=1", []string{"example.com", "example.com"}},
		"/301":    {CatOK, 2, "/png", nil},
		"/302":    {CatOK, 2, "/png", nil},
		"/303":    {CatOK, 2, "/png", nil},
		"/307":    {CatOK, 2, "/png", nil},
		"/308":    {CatOK, 2, "/png", nil},
		"/cdn":    {CatOK, 2, "/png", []string{"example.com", "cdn.example.com"}},
		"/scheme": {CatOK, 2, "/png", []string{"example.com", "cdn.example.com"}},
		"/lan":    {CatRefusedAddress, 1, "/lan", []string{"example.com", "lan.example.com"}},
		"/listed": {CatRefusedListed, 1, "/listed", []string{"example.com"}},
		"/redir":  {CatRefusedListed, 1, "/redir", []string{"example.com"}},
		"/http":   {CatRefusedAddress, 1, "/http", []string{"example.com"}},
		"/port":   {CatRefusedPort, 1, "/port", []string{"example.com"}},
		"/ip":     {CatRefusedAddress, 1, "/ip", []string{"example.com"}},
		"/long":   {CatRefusedAddress, 1, "/long", []string{"example.com"}},
		"/none":   {CatRedirect, 1, "/none", nil},
		"/two":    {CatRedirect, 1, "/two", nil},
		"/c0":     {CatOK, 4, "/c3", nil},
		"/d0":     {CatRedirect, 4, "/d3", nil},
	} {
		e.hits.Store(0)
		e.mu.Lock()
		e.reqs, e.queried, e.dialed = nil, nil, nil
		e.mu.Unlock()
		r := e.fetch("https://example.com" + path)
		if r.Cat != w.cat || e.hits.Load() != w.hits {
			t.Errorf("%s: %q after %d requests, want %q after %d", path, r.Cat, e.hits.Load(), w.cat, w.hits)
			continue
		}
		e.mu.Lock()
		if last := e.reqs[len(e.reqs)-1]; last.URL.RequestURI() != w.path {
			t.Errorf("%s: last request %s", path, last.URL.RequestURI())
		}
		if w.hosts != nil && !slices.Equal(e.queried, w.hosts) {
			t.Errorf("%s: resolved %v", path, e.queried)
		}
		// One fresh resolve per hop, and a dial only for what was allowed.
		if len(e.dialed) != int(w.hits) {
			t.Errorf("%s: %d dials", path, len(e.dialed))
		}
		e.mu.Unlock()
	}
}

func TestDeadline(t *testing.T) {
	defer func(d time.Duration) { fetchWait = d }(fetchWait)
	fetchWait = 300 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngBytes[:20])
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	start := time.Now()
	if r := e.fetch("https://example.com/stall"); r.Cat != CatTimeout {
		t.Errorf("stalled body: %q", r.Cat)
	}
	if d := time.Since(start); d > fetchWait+time.Second {
		t.Errorf("took %v", d)
	}
}

func TestMessageBudget(t *testing.T) {
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/png":   image("image/png", pngBytes),
		"/html":  image("image/png", htmlBytes),
		"/redir": redirectTo(302, "/png"),
		"/chunked": func(w http.ResponseWriter, r *http.Request) {
			image("image/png", pngBytes)(w, r)
			w.(http.Flusher).Flush()
		},
	}))
	ctx := context.Background()

	m := NewMessageBudget(MaxURLs-1, 0)
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatOK {
		t.Fatalf("60th: %q", r.Cat)
	}
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatBudget {
		t.Errorf("61st: %q", r.Cat)
	}
	if u, b := m.Used(); u != MaxURLs || b != int64(len(pngBytes)) || e.hits.Load() != 1 {
		t.Errorf("used %d URLs %d bytes, %d requests", u, b, e.hits.Load())
	}

	// Failures spend: a 404 a URL, a wrong type its bytes. A redirect's hop
	// spends no URL of the message, but its bytes count.
	m = NewMessageBudget(0, 0)
	e.f.Fetch(ctx, "work", m, "https://example.com/missing")
	e.f.Fetch(ctx, "work", m, "https://example.com/html")
	e.f.Fetch(ctx, "work", m, "https://example.com/redir")
	if u, b := m.Used(); u != 3 || b != int64(len(htmlBytes)+len(pngBytes)) {
		t.Errorf("used %d URLs %d bytes", u, b)
	}

	// Bytes: a known length past what is left is refused unread; an unknown
	// one is cut where the budget ends.
	m = NewMessageBudget(0, MaxMessageBytes-50)
	hits := e.hits.Load()
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatBudget {
		t.Errorf("over the message's bytes: %q", r.Cat)
	}
	if _, b := m.Used(); b != MaxMessageBytes-50 || e.hits.Load() != hits+1 {
		t.Errorf("read %d", b)
	}
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/chunked"); r.Cat != CatBudget {
		t.Errorf("chunked over the message's bytes: %q", r.Cat)
	}
	if _, b := m.Used(); b < MaxMessageBytes {
		t.Errorf("chunked read only %d", b)
	}
	hits = e.hits.Load()
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/png"); r.Cat != CatBudget || e.hits.Load() != hits {
		t.Errorf("spent message: %q", r.Cat)
	}
	// Exactly what is left is enough.
	m = NewMessageBudget(0, MaxMessageBytes-int64(len(pngBytes)))
	if r := e.f.Fetch(ctx, "work", m, "https://example.com/chunked"); r.Cat != CatOK {
		t.Errorf("exact fit: %q", r.Cat)
	}
	if r := e.f.Fetch(ctx, "work", nil, "https://example.com/png"); r.Cat != CatBudget {
		t.Errorf("nil budget: %q", r.Cat)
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
	release := make(chan struct{})
	e := newEnv(t, routes(map[string]http.HandlerFunc{
		"/slow": func(w http.ResponseWriter, r *http.Request) {
			<-release
			image("image/png", pngBytes)(w, r)
		},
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
	// Four overall: with all four taken, a fifth gives up when its caller does.
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	if r := e.f.Fetch(short, "work", NewMessageBudget(0, 0), "https://d.example.com/png"); r.Cat != CatBusy {
		t.Errorf("fifth: %q", r.Cat)
	}
	cancel()
	if n := e.hits.Load(); n != 4 {
		t.Errorf("%d requests", n)
	}
	close(release)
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
	release := make(chan struct{})
	e := newEnv(t, func(w http.ResponseWriter, r *http.Request) {
		<-release
		image("image/png", pngBytes)(w, r)
	})
	var wg sync.WaitGroup
	for _, h := range []string{"a", "b", "c", "d"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r := e.fetch("https://" + h + ".example.com/slow"); r.Cat != CatOK {
				t.Errorf("%s: %q", h, r.Cat)
			}
		}()
	}
	e.waitHits(4)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if r := e.f.Fetch(ctx, "work", NewMessageBudget(0, 0), "https://e.example.com/slow"); r.Cat != CatBusy {
		t.Errorf("fifth host: %q", r.Cat)
	}
	if n := e.hits.Load(); n != 4 {
		t.Errorf("%d requests at once", n)
	}
	close(release)
	wg.Wait()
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
