// Package imgproxy fetches the remote images a message names, for the
// server to serve from its own origin (docs/trackers.md, step 4). It is
// the only code that fetches a URL a message chose. Every hop meets the
// URL contract before DNS, resolves once to public IPv4 only, and dials
// the address it checked. Nothing about a fetch leaves the package but
// the image or a category: a URL and a host are mail content, and the
// package logs nothing.
package imgproxy

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jmckible/pneu/internal/unsub"
)

// Result categories: the only thing a fetch says about what went wrong.
// Transport failures and non-200 answers are named as unsub's are
// (`http-4xx` and the like).
const (
	CatOK             = "ok"
	CatRefusedAddress = "refused-address" // not https, not a plain DNS name, over-long, or resolved to an address that isn't public IPv4
	CatRefusedPort    = "refused-port"    // https on a port other than 443
	CatRefusedListed  = "refused-listed"  // a drop host or a redirector of trackers.js
	CatNoTable        = "no-table"        // the fetcher has no valid trackers table
	CatBudget         = "budget"          // a message, hourly or byte budget is spent
	CatBusy           = "busy"            // the caller gave up waiting for a slot
	CatRedirect       = "redirect"        // a fourth redirect, or not exactly one Location, or one empty or only a fragment
	CatPartial        = "partial"         // 206, or a 200 with Content-Range
	CatEncoding       = "encoding"        // a Content-Encoding other than identity
	CatSize           = "size"            // over MaxImageBytes
	CatType           = "type"            // not PNG, JPEG, GIF or WebP, or the header disagrees
	CatTimeout        = unsub.CatTimeout
	CatTLS            = unsub.CatTLS
	CatDNS            = unsub.CatDNS
	CatConnect        = unsub.CatConnect
	CatProtocol       = unsub.CatProtocol
)

const (
	UserAgent = "Mozilla/5.0 (compatible; pneu image proxy)"
	accept    = "image/webp,image/png,image/jpeg,image/gif"

	maxURLBytes   = 2048
	maxRedirects  = 3
	maxRespHeader = 16 << 10
	maxFetches    = 4
	maxPerHost    = 2
)

// fetchWait is the one deadline over a fetch, from its first DNS query to
// the last byte of the last hop; a var only so a test can wait out a
// shorter one.
var fetchWait = 30 * time.Second

var (
	errBudget  = errors.New("imgproxy: budget")
	errOneConn = errors.New("imgproxy: a hop has one connection")
	errProto   = errors.New("imgproxy: a protocol other than HTTP/1.1")
)

// Result is a fetch's outcome: on CatOK the bytes as they came and our
// type for them, never the remote's header.
type Result struct {
	Cat  string
	Type string
	Body []byte
}

// Fetcher fetches images under the URL contract and the budgets. One
// serves every account; the concurrency and hourly ceilings are its own.
type Fetcher struct {
	table  *Table
	limits Limits

	// Tests replace these; nothing else does.
	resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	allowed func(netip.Addr) bool
	tls     *tls.Config
	now     func() time.Time

	global chan struct{}

	mu       sync.Mutex
	hosts    map[string]*hostSlots
	accounts map[string]*window
	all      *window
}

type hostSlots struct {
	ch    chan struct{}
	users int
}

// New makes a fetcher. A nil table, or one ParseTable didn't make,
// refuses every URL with CatNoTable. The fetcher keeps its own copy of
// the table, so a caller that later overwrites *t changes nothing.
func New(t *Table, l Limits) *Fetcher {
	var tab *Table
	if t != nil && t.ok {
		c := *t
		tab = &c
	}
	d := &net.Dialer{Control: controlPublic}
	return &Fetcher{
		table:  tab,
		limits: l.withDefaults(),
		resolve: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		},
		dial:     d.DialContext,
		allowed:  unsub.PublicIPv4,
		now:      time.Now,
		global:   make(chan struct{}, maxFetches),
		hosts:    map[string]*hostSlots{},
		accounts: map[string]*window{},
	}
}

// controlPublic runs on the socket before it connects: the address the
// kernel is about to be handed must be public IPv4, port 443.
func controlPublic(network, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || network != "tcp4" || ap.Port() != 443 || !unsub.PublicIPv4(ap.Addr()) {
		return errors.New("imgproxy: not a public address")
	}
	return nil
}

// Check is the URL contract alone: CatOK, or the refusal a fetch of
// rawURL would return before any DNS query.
func (f *Fetcher) Check(rawURL string) string {
	_, cat := f.check(rawURL)
	return cat
}

func (f *Fetcher) check(raw string) (*url.URL, string) {
	if f.table == nil {
		return nil, CatNoTable
	}
	if len(raw) > maxURLBytes {
		return nil, CatRefusedAddress
	}
	u, err := url.Parse(raw)
	if err != nil || strings.ToLower(u.Scheme) != "https" || !unsub.WebURLOK(u) {
		return nil, CatRefusedAddress
	}
	if p := u.Port(); p != "" && p != "443" {
		return nil, CatRefusedPort
	}
	if h := u.Hostname(); f.table.Drop(h) || f.table.Redirector(h) {
		return nil, CatRefusedListed
	}
	// What is sent is the URL as Go writes it, which escapes what the
	// sender left raw.
	if len(u.String()) > maxURLBytes {
		return nil, CatRefusedAddress
	}
	return u, CatOK
}

// Fetch fetches one image of a message for account, spending its budget.
// A refusal by the URL contract spends nothing, and neither does giving up
// on a slot. A hop is admitted once its slots are held, just before DNS:
// the first spends one of the message's URLs, and every hop a request of
// the hourly ceilings; every byte read is spent, whether or not it ends
// in an image. Past a ceiling it returns CatBudget at once. Waiting for
// the first slots is bounded by ctx alone.
func (f *Fetcher) Fetch(ctx context.Context, account string, m *MessageBudget, rawURL string) Result {
	u, cat := f.check(rawURL)
	if cat != CatOK {
		return Result{Cat: cat}
	}
	if m == nil || f.spent(account, m, true) {
		return Result{Cat: CatBudget}
	}
	select {
	case f.global <- struct{}{}:
	case <-ctx.Done():
		return Result{Cat: CatBusy}
	}
	defer func() { <-f.global }()
	// The global slot is always taken before a host's and a host's is
	// never held while waiting, so a redirect to a busy host can't deadlock.
	release, ok := f.hostSlot(ctx, u.Hostname())
	if !ok {
		return Result{Cat: CatBusy}
	}
	if !f.admit(account, m, true) {
		release()
		return Result{Cat: CatBudget}
	}
	dctx, cancel := context.WithTimeout(ctx, fetchWait)
	defer cancel()
	// done closes the hop's socket, always before its host slot is
	// released: nothing is read from a sender's server after that.
	for hop := 0; ; hop++ {
		resp, done, cat := f.request(dctx, u)
		if cat != CatOK {
			release()
			return Result{Cat: cat}
		}
		// Trailers are headers no check has seen, on any answer. Go moves a
		// chunked answer's declared Trailer into resp.Trailer and keeps any
		// other's; an undeclared one is seen only once a body is read.
		if len(resp.Trailer) > 0 || len(resp.Header.Values("Trailer")) > 0 {
			done()
			release()
			return Result{Cat: CatProtocol}
		}
		if !redirect(resp.StatusCode) {
			r := f.answer(dctx, account, m, resp)
			done()
			release()
			return r
		}
		locs := resp.Header.Values("Location")
		done()
		release()
		if hop == maxRedirects || len(locs) != 1 || locs[0] == "" || locs[0][0] == '#' {
			return Result{Cat: CatRedirect}
		}
		next, err := u.Parse(locs[0])
		if err != nil {
			return Result{Cat: CatRedirect}
		}
		if u, cat = f.check(next.String()); cat != CatOK {
			return Result{Cat: cat}
		}
		if f.spent(account, m, false) {
			return Result{Cat: CatBudget}
		}
		if release, ok = f.hostSlot(dctx, u.Hostname()); !ok {
			return Result{Cat: CatTimeout}
		}
		if !f.admit(account, m, false) {
			release()
			return Result{Cat: CatBudget}
		}
	}
}

func redirect(code int) bool {
	switch code {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

// hostSlot waits for one of a host's maxPerHost slots.
func (f *Fetcher) hostSlot(ctx context.Context, host string) (func(), bool) {
	host, _ = normHost(host) // ASCII: the contract has passed it
	f.mu.Lock()
	hs := f.hosts[host]
	if hs == nil {
		hs = &hostSlots{ch: make(chan struct{}, maxPerHost)}
		f.hosts[host] = hs
	}
	hs.users++
	f.mu.Unlock()
	leave := func() {
		f.mu.Lock()
		if hs.users--; hs.users == 0 {
			delete(f.hosts, host)
		}
		f.mu.Unlock()
	}
	select {
	case hs.ch <- struct{}{}:
		return func() { <-hs.ch; leave() }, true
	case <-ctx.Done():
		leave()
		return nil, false
	}
}

// request makes one hop: resolve once, refuse unless every answer is
// allowed, dial the first and run the TLS handshake on it here, under
// ctx (a transport detaches its own dials from the request's context),
// and GET over a transport made for this hop alone that has that one
// connection and can get no other. The returned func closes the socket
// and then the rest; on an error request has done that itself.
func (f *Fetcher) request(ctx context.Context, u *url.URL) (*http.Response, func(), string) {
	host := u.Hostname()
	addrs, err := f.resolve(ctx, host)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, CatTimeout
		}
		return nil, nil, CatDNS
	}
	if len(addrs) == 0 {
		return nil, nil, CatDNS
	}
	for _, a := range addrs {
		if a.Unmap().Is6() || !f.allowed(a) {
			return nil, nil, CatRefusedAddress
		}
	}
	conn, err := f.connect(ctx, host, netip.AddrPortFrom(addrs[0].Unmap(), 443).String())
	if err != nil {
		return nil, nil, unsub.ErrCategory(ctx, err)
	}
	slot := new(atomic.Pointer[hopConn])
	slot.Store(conn)
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errOneConn
		},
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			if c := slot.Swap(nil); c != nil {
				return c, nil
			}
			return nil, errOneConn
		},
		MaxResponseHeaderBytes: maxRespHeader,
		DisableKeepAlives:      true,
		DisableCompression:     true,
	}
	fail := func() { conn.Close(); tr.CloseIdleConnections() }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		fail()
		return nil, nil, CatRefusedAddress
	}
	req.Header = http.Header{"User-Agent": {UserAgent}, "Accept": {accept}}
	// The read loop neither drains a closed body nor keeps the connection.
	req.Close = true
	// RoundTrip, not a Client: no jar, no Referer, and no redirect followed
	// but by the loop in Fetch.
	resp, err := tr.RoundTrip(req)
	if err != nil {
		fail()
		return nil, nil, unsub.ErrCategory(ctx, err)
	}
	return resp, func() { conn.Close(); resp.Body.Close(); tr.CloseIdleConnections() }, CatOK
}

// connect dials addr, the pinned answer, and runs the TLS handshake for
// host offering HTTP/1.1 alone, both under ctx, with ctx's deadline on
// the socket.
func (f *Fetcher) connect(ctx context.Context, host, addr string) (*hopConn, error) {
	raw, err := f.dial(ctx, "tcp4", addr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		if err := raw.SetDeadline(dl); err != nil {
			raw.Close()
			return nil, err
		}
	}
	var tc *tls.Config
	if f.tls != nil {
		tc = f.tls.Clone()
	} else {
		tc = &tls.Config{}
	}
	tc.ServerName = host
	tc.NextProtos = []string{"http/1.1"}
	tc.MinVersion = tls.VersionTLS12
	c := tls.Client(raw, tc)
	if err := c.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	if p := c.ConnectionState().NegotiatedProtocol; p != "" && p != "http/1.1" {
		raw.Close()
		return nil, errProto
	}
	return &hopConn{tc: c, raw: raw, wrote: make(chan struct{}), closed: make(chan struct{})}, nil
}

// hopConn is a hop's connection as its transport sees it.
//
//   - Nothing is read before the first write. The transport starts
//     reading as soon as it has the connection, before it counts the
//     request it will send, and logs, quoted, bytes that arrive in that
//     gap (persistConn.readLoopPeekFailLocked). Once a write has begun
//     the transport is expecting an answer, and what arrives is read as
//     one.
//   - Deadlines are the fetch's, on the socket: the transport's
//     Set*Deadline calls change nothing.
//   - Close closes the socket without TLS's close_notify, whose write
//     would take a deadline of its own.
type hopConn struct {
	tc        *tls.Conn
	raw       net.Conn
	wrote     chan struct{}
	wroteOnce sync.Once
	closed    chan struct{}
	closeOnce sync.Once
}

func (c *hopConn) Read(p []byte) (int, error) {
	select {
	case <-c.wrote:
	case <-c.closed:
		return 0, net.ErrClosed
	}
	return c.tc.Read(p)
}

func (c *hopConn) Write(p []byte) (int, error) {
	c.wroteOnce.Do(func() { close(c.wrote) })
	return c.tc.Write(p)
}

func (c *hopConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.raw.Close()
}

func (c *hopConn) LocalAddr() net.Addr                  { return c.raw.LocalAddr() }
func (c *hopConn) RemoteAddr() net.Addr                 { return c.raw.RemoteAddr() }
func (c *hopConn) SetDeadline(time.Time) error          { return nil }
func (c *hopConn) SetReadDeadline(time.Time) error      { return nil }
func (c *hopConn) SetWriteDeadline(time.Time) error     { return nil }
func (c *hopConn) ConnectionState() tls.ConnectionState { return c.tc.ConnectionState() }

// answer judges a non-redirect answer and reads its body.
func (f *Fetcher) answer(ctx context.Context, account string, m *MessageBudget, resp *http.Response) Result {
	switch {
	case resp.StatusCode == http.StatusPartialContent || len(resp.Header.Values("Content-Range")) > 0:
		return Result{Cat: CatPartial}
	case resp.StatusCode != http.StatusOK:
		return Result{Cat: "http-" + strconv.Itoa(resp.StatusCode/100) + "xx"}
	}
	for _, e := range resp.Header.Values("Content-Encoding") {
		if e = strings.TrimSpace(e); e != "" && !strings.EqualFold(e, "identity") {
			return Result{Cat: CatEncoding}
		}
	}
	if resp.ContentLength > MaxImageBytes {
		return Result{Cat: CatSize}
	}
	if resp.ContentLength > f.remaining(account, m) {
		return Result{Cat: CatBudget}
	}
	body, err := io.ReadAll(io.LimitReader(&meter{f: f, account: account, m: m, r: resp.Body, left: resp.ContentLength}, MaxImageBytes+1))
	if err != nil {
		if errors.Is(err, errBudget) {
			return Result{Cat: CatBudget}
		}
		return Result{Cat: unsub.ErrCategory(ctx, err)}
	}
	if len(resp.Trailer) > 0 {
		return Result{Cat: CatProtocol}
	}
	if len(body) > MaxImageBytes {
		return Result{Cat: CatSize}
	}
	typ := http.DetectContentType(body[:min(len(body), 512)])
	switch typ {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return Result{Cat: CatType}
	}
	cts := resp.Header.Values("Content-Type")
	if len(cts) != 1 {
		return Result{Cat: CatType}
	}
	if mt, _, err := mime.ParseMediaType(cts[0]); (err != nil && !errors.Is(err, mime.ErrInvalidMediaParameter)) || mt != typ {
		return Result{Cat: CatType}
	}
	return Result{Cat: CatOK, Type: typ, Body: body}
}

// meter spends the byte budgets as a body is read: nothing is read but
// what a reservation covers. With a declared length it stops there and
// says EOF itself, so a body that fits exactly never asks for more.
// Without one, a read that fills a reservation that took a budget's last
// byte ends the body as errBudget, even if the reader says EOF with those
// bytes: the ceiling is never passed by a byte, telling the end from one
// byte more would take reading it, and the answer mustn't depend on how
// the sender framed its last chunk.
type meter struct {
	f       *Fetcher
	account string
	m       *MessageBudget
	r       io.Reader
	left    int64 // of the declared length; negative for none
}

func (r *meter) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	want := int64(len(p))
	if r.left >= 0 {
		if r.left == 0 {
			return 0, io.EOF
		}
		want = min(want, r.left)
	}
	res := r.f.reserve(r.account, r.m, want)
	if res.n == 0 {
		return 0, errBudget
	}
	k, err := r.r.Read(p[:res.n])
	r.f.refund(res, r.m, res.n-int64(k))
	if r.left >= 0 {
		r.left -= int64(k)
	}
	if int64(k) == res.n && (res.n < want || (r.left < 0 && res.last)) {
		return k, errBudget
	}
	return k, err
}
