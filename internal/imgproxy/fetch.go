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
	CatRedirect       = "redirect"        // a fourth redirect, or not exactly one Location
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

var errBudget = errors.New("imgproxy: budget")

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
	all      window
}

type hostSlots struct {
	ch    chan struct{}
	users int
}

// New makes a fetcher. A nil table refuses every URL with CatNoTable.
func New(t *Table, l Limits) *Fetcher {
	d := &net.Dialer{Control: controlPublic}
	return &Fetcher{
		table:  t,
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
	return u, CatOK
}

// Fetch fetches one image of a message for account, spending its budget.
// A refusal by the URL contract spends nothing; anything that gets as far
// as DNS spends one of the message's URLs, a request of the hourly
// ceilings for each hop, and every byte read, whether or not it ends in
// an image. Past a ceiling it returns CatBudget at once. Waiting for a
// slot is bounded by ctx alone.
func (f *Fetcher) Fetch(ctx context.Context, account string, m *MessageBudget, rawURL string) Result {
	u, cat := f.check(rawURL)
	if cat != CatOK {
		return Result{Cat: cat}
	}
	if m == nil || !f.startURL(account, m) {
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
	dctx, cancel := context.WithTimeout(ctx, fetchWait)
	defer cancel()
	for hop := 0; ; hop++ {
		resp, done, cat := f.request(dctx, u)
		if cat != CatOK {
			release()
			return Result{Cat: cat}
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
		if hop == maxRedirects || len(locs) != 1 {
			return Result{Cat: CatRedirect}
		}
		next, err := u.Parse(locs[0])
		if err != nil {
			return Result{Cat: CatRedirect}
		}
		if u, cat = f.check(next.String()); cat != CatOK {
			return Result{Cat: cat}
		}
		if !f.startHop(account) {
			return Result{Cat: CatBudget}
		}
		if release, ok = f.hostSlot(dctx, u.Hostname()); !ok {
			return Result{Cat: CatTimeout}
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
	host = normHost(host)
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
// allowed, and GET over a transport made for this hop alone, dialling
// only the first answer.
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
	pinned := netip.AddrPortFrom(addrs[0].Unmap(), 443).String()

	var tc *tls.Config
	if f.tls != nil {
		tc = f.tls.Clone()
	} else {
		tc = &tls.Config{}
	}
	tc.ServerName = host
	tc.MinVersion = tls.VersionTLS12
	tr := &http.Transport{
		Proxy: nil,
		// The name is ignored: DNS was answered once, above, and vetted.
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return f.dial(ctx, "tcp4", pinned)
		},
		TLSClientConfig:        tc,
		MaxResponseHeaderBytes: maxRespHeader,
		DisableKeepAlives:      true,
		DisableCompression:     true,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		tr.CloseIdleConnections()
		return nil, nil, CatRefusedAddress
	}
	req.Header = http.Header{"User-Agent": {UserAgent}, "Accept": {accept}}
	// RoundTrip, not a Client: no jar, no Referer, and no redirect followed
	// but by the loop in Fetch.
	resp, err := tr.RoundTrip(req)
	if err != nil {
		tr.CloseIdleConnections()
		return nil, nil, unsub.ErrCategory(ctx, err)
	}
	return resp, func() { resp.Body.Close(); tr.CloseIdleConnections() }, CatOK
}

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
	body, err := io.ReadAll(io.LimitReader(&meter{f: f, account: account, m: m, r: resp.Body}, MaxImageBytes+1))
	if err != nil {
		if errors.Is(err, errBudget) {
			return Result{Cat: CatBudget}
		}
		return Result{Cat: unsub.ErrCategory(ctx, err)}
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

// meter spends the byte budgets as a body is read, reserving each read
// before it happens.
type meter struct {
	f       *Fetcher
	account string
	m       *MessageBudget
	r       io.Reader
}

func (r *meter) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n := r.f.reserve(r.account, r.m, int64(len(p)))
	if n == 0 {
		// Spent: a body that has ended is still whole, one byte more isn't.
		var b [1]byte
		k, err := r.r.Read(b[:])
		if k > 0 {
			r.f.charge(r.account, r.m, int64(k))
			return 0, errBudget
		}
		return 0, err
	}
	k, err := r.r.Read(p[:n])
	r.f.refund(r.account, r.m, n-int64(k))
	return k, err
}
