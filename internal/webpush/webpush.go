// Package webpush is pneu's one boundary with a push service (docs/phone.md
// "Web Push"): RFC 8291 payload encryption over RFC 8188's aes128gcm,
// RFC 8292 VAPID, and one RFC 8030 POST per message, written on the
// standard library alone.
//
// A subscription comes from a page on the phone's origin, so it is
// attacker-influenced input and this package is the SSRF wall:
// ParseSubscription takes only an https endpoint on a fixed host list
// (Apple's), and the dialer refuses the whole connection if the host
// resolves to any address that isn't public (loopback, private,
// link-local, the tailnet's range, special-purpose blocks), connecting
// only to the addresses it checked, with the socket's address checked
// once more before connect.
//
// Each send owns one connection, dialed and closed within its deadline,
// and one transport's RoundTrip on it: no redirects, no proxy from the
// environment, normal certificate checks, a bounded time per send.
// Only the answer's status is read, never its body; every failure is an
// *Error naming the operation and a local Code. Nothing a push service
// wrote is returned as text, and the package never logs. Secrets (the
// VAPID key, a subscription's keys, its endpoint, which is a capability)
// never appear in an error or in how a value prints.
package webpush

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmckible/pneu/internal/webpush/internal/testhook"
)

// Message bounds and defaults (docs/phone.md "Sending": an hour's TTL, so
// a phone's removal can't be outlived by a queued message for longer;
// Urgency high).
const (
	DefaultTTL     = time.Hour
	MaxTTL         = time.Hour
	DefaultTimeout = 10 * time.Second
	maxHeaderBytes = 16 << 10
)

// Urgency is RFC 8030's Urgency header.
type Urgency string

const (
	UrgencyVeryLow Urgency = "very-low"
	UrgencyLow     Urgency = "low"
	UrgencyNormal  Urgency = "normal"
	UrgencyHigh    Urgency = "high"
)

// Message is one push.
type Message struct {
	// Payload is the plaintext, at most MaxPayload bytes; it is padded to
	// Padded before encryption, so every body is BodySize bytes.
	Payload []byte
	// TTL is how long the push service may hold it: whole seconds,
	// 0 < TTL <= MaxTTL; zero means DefaultTTL.
	TTL time.Duration
	// Urgency; empty means UrgencyHigh.
	Urgency Urgency
	// Topic, if set, is exactly as Key.Topic makes it: 1 to 32 base64url
	// characters. Empty sends none.
	Topic string
}

// Options configure a Client.
type Options struct {
	Key *Key // the VAPID key; required
	// Contact is the VAPID sub: an https URL or a mailto: URI. pneu's is
	// the project's URL, from config, never the user's address by default.
	Contact string
	Now     func() time.Time // the clock for exp and Retry-After; default time.Now
	Timeout time.Duration    // per send, start to status; default DefaultTimeout
}

// Client sends Web Push messages. Safe for concurrent use.
type Client struct {
	dial  *dialer
	roots *x509.CertPool   // nil: the system's
	mono  func() time.Time // the clock a send's elapsed time is read on
	opts  Options
	// exchange is one request on a connection of its own: exchangeTLS,
	// or a test's spy in its place.
	exchange func(ctx context.Context, host string, req *http.Request, w *wire) (*http.Response, func(), error)
}

// New makes a Client.
func New(opts Options) (*Client, error) {
	if opts.Key == nil || opts.Key.parts() == nil {
		return nil, errors.New("webpush: no VAPID key")
	}
	if !validContact(opts.Contact) {
		return nil, errors.New("webpush: the VAPID contact must be an https URL or a mailto: URI")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	c := &Client{dial: newDialer(), mono: time.Now, opts: opts}
	c.exchange = c.exchangeTLS
	return c, nil
}

func init() {
	testhook.Install = func(client any, h testhook.Hooks) {
		c := client.(*Client)
		if h.Resolve != nil {
			c.dial.resolve = h.Resolve
		}
		if h.Connect != nil {
			c.dial.connect = h.Connect
		}
		if h.Roots != nil {
			c.roots = h.Roots
		}
		if h.Mono != nil {
			c.mono = h.Mono
		}
	}
}

// Each send owns its connection (docs/phone.md "As built: step 4", the
// second review): Send dials it and runs its TLS handshake itself, inside
// the send's deadline, sets that deadline on the socket, hands it to a
// transport made for this one request, and closes it when it returns,
// whatever happened. A transport given only a host dials for itself, and
// detaches that dial from the request's cancellation so a later request
// may use it: a send that gave up mid-handshake could leave a connection
// behind, pooled, with nothing ever sent on it.

// errOneConn refuses the transport any connection but the send's own.
var errOneConn = errors.New("webpush: one connection per send")

// errProto: the handshake settled on a protocol the transport won't
// speak.
var errProto = errors.New("webpush: an application protocol the transport doesn't speak")

// tlsConfig is a send's TLS: the push host's name checked against the
// system's roots (a test's, through the hook), offering the protocols in
// offer.
func (c *Client) tlsConfig(host string, offer []string) *tls.Config {
	return &tls.Config{
		ServerName: host,
		RootCAs:    c.roots,
		NextProtos: offer,
		MinVersion: tls.VersionTLS12,
	}
}

// connect dials host:443 through the checked dialer and runs the TLS
// handshake offering offer, both under ctx, with ctx's deadline on the
// socket. A negotiated protocol outside offer is refused (errProto, a
// network failure), though crypto/tls already refuses one it didn't
// advertise; none negotiated is HTTP/1.1.
func (c *Client) connect(ctx context.Context, host string, offer []string) (*sendConn, error) {
	raw, err := c.dial.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(pushPort)))
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		if err := raw.SetDeadline(dl); err != nil {
			raw.Close()
			return nil, err
		}
	}
	tc := tls.Client(raw, c.tlsConfig(host, offer))
	if err := tc.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	if p := tc.ConnectionState().NegotiatedProtocol; p != "" && !slices.Contains(offer, p) {
		raw.Close()
		return nil, errProto
	}
	return newSendConn(tc, raw), nil
}

// transport is one send's: it has the connection handed to it through
// slot, once, and can get no other. HTTP/2 is kept where the transport
// has it (net/http reads the protocol from the connection's
// ConnectionState). offer is what the TLS handshake may offer: what this
// transport will speak. HTTP/2 is configured when the transport is first
// used (CloseIdleConnections runs that, Go 1.27 transport.go:950) and is
// absent under GODEBUG=http2client=0; then an h2 connection would get
// HTTP/1 written to it, so h2 isn't offered.
func (c *Client) transport(host string) (tr *http.Transport, slot *atomic.Pointer[sendConn], offer []string) {
	want := net.JoinHostPort(host, strconv.Itoa(pushPort))
	slot = new(atomic.Pointer[sendConn])
	tr = &http.Transport{
		Proxy: nil, // never from the environment
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errOneConn
		},
		DialTLSContext: func(_ context.Context, _, addr string) (net.Conn, error) {
			if addr != want {
				return nil, errOneConn
			}
			if conn := slot.Swap(nil); conn != nil {
				return conn, nil
			}
			return nil, errOneConn
		},
		DisableKeepAlives:      true,
		ForceAttemptHTTP2:      true,
		DisableCompression:     true, // no Accept-Encoding: the body is never read
		ResponseHeaderTimeout:  c.opts.Timeout,
		MaxResponseHeaderBytes: maxHeaderBytes,
	}
	tr.CloseIdleConnections()
	offer = []string{"http/1.1"}
	if tr.TLSNextProto["h2"] != nil {
		offer = []string{"h2", "http/1.1"}
	}
	return tr, slot, offer
}

// exchangeTLS sends req on a connection of its own. The returned func
// closes the socket and the transport's state; the caller calls it once
// the answer's status and headers are read, before closing the body.
//
// The transport's RoundTrip is called directly, never through an
// http.Client: a client would parse a redirect's Location (failing a
// malformed one as a network error) and could follow it; a 3xx here is
// an answer, classified by its status alone.
func (c *Client) exchangeTLS(ctx context.Context, host string, req *http.Request, w *wire) (*http.Response, func(), error) {
	tr, slot, offer := c.transport(host)
	conn, err := c.connect(ctx, host, offer)
	if err != nil {
		return nil, nil, err
	}
	conn.started = &w.started
	if conn.ConnectionState().NegotiatedProtocol == "h2" {
		w.h2.Store(true)
	} else {
		conn.w = w
	}
	slot.Store(conn)
	done := func() {
		conn.Close()
		tr.CloseIdleConnections()
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		done()
		return nil, nil, err
	}
	return resp, done, nil
}

// sendConn is a send's connection as its transport sees it.
//
//   - Nothing is read before the first write. HTTP/1's transport starts
//     reading as soon as it has the connection, before it counts the
//     request it will send; bytes the far side sends first would reach
//     its idle-connection check, which logs them quoted
//     (persistConn.readLoopPeekFailLocked). Once a write has begun the
//     transport is expecting an answer, and what arrives is read as one.
//   - Deadlines are ours: the transport's Set*Deadline calls change
//     nothing, so nothing extends the send's.
//   - Close closes the socket without TLS's close_notify, whose write
//     would take a deadline of its own five seconds out.
type sendConn struct {
	tc        *tls.Conn
	raw       net.Conn
	w         *wire // HTTP/1: watches what is written for the body's end
	started   *atomic.Bool
	wrote     chan struct{}
	wroteOnce sync.Once
	closed    chan struct{}
	closeOnce sync.Once
}

func newSendConn(tc *tls.Conn, raw net.Conn) *sendConn {
	return &sendConn{tc: tc, raw: raw, wrote: make(chan struct{}), closed: make(chan struct{})}
}

func (c *sendConn) Read(p []byte) (int, error) {
	select {
	case <-c.wrote:
	case <-c.closed:
		return 0, net.ErrClosed
	}
	return c.tc.Read(p)
}

func (c *sendConn) Write(p []byte) (int, error) {
	// Before the bytes go: a write that has begun may have put some out.
	if c.started != nil {
		c.started.Store(true)
	}
	c.wroteOnce.Do(func() { close(c.wrote) })
	n, err := c.tc.Write(p)
	if err == nil && c.w != nil {
		c.w.wrote(p[:n])
	}
	return n, err
}

// wire says when a request's body is all on the connection: written and
// flushed, handed to the socket. An answer can come before that (a 201
// while the service withholds HTTP/2 credit for the body, or HTTP/1's
// reader while its writer runs), and a send whose body didn't go out
// whole isn't delivered.
//
//   - HTTP/2: httptrace's WroteRequest with no error. The client writes
//     each DATA frame and flushes it (internal/http2/transport.go
//     1745-1753, "all WriteData frames above get a flush") before
//     writeRequestBody returns nil, and only then fires WroteRequest
//     (1351-1366); a body cut short fires it with an error.
//   - HTTP/1: not WroteRequest, which fires in Request.write's defer
//     (request.go 597) before the writer's final bufio flush
//     (transport.go 2853-2854). Instead the connection watches the
//     plaintext the transport writes, above TLS: the body is the last
//     thing in an HTTP/1 request with a Content-Length, so it is all
//     out once a completed write leaves the stream ending with exactly
//     its bytes (random ciphertext: nothing else ends that way).
//
// A WroteRequest with an error, either protocol, means the body did not
// all go out (lost: closed at once, without waiting the deadline out).
type wire struct {
	// started: the transport has begun a write on the connection (any
	// byte, HTTP/2's preface included). Read once the connection is
	// closed, false proves nothing of the request went out.
	started  atomic.Bool
	body     []byte
	h2       atomic.Bool
	mu       sync.Mutex
	tail     []byte
	once     sync.Once
	sent     chan struct{}
	lostOnce sync.Once
	lost     chan struct{}
}

func newWire(body []byte) *wire {
	return &wire{body: body, tail: make([]byte, 0, len(body)), sent: make(chan struct{}), lost: make(chan struct{})}
}

func (w *wire) mark() { w.once.Do(func() { close(w.sent) }) }

func (w *wire) fail() { w.lostOnce.Do(func() { close(w.lost) }) }

// wroteRequest is httptrace's WroteRequest.
func (w *wire) wroteRequest(i httptrace.WroteRequestInfo) {
	switch {
	case i.Err != nil:
		w.fail()
	case w.h2.Load():
		w.mark()
	}
}

// wrote takes p, just written whole, and marks the body sent when the
// stream so far ends with it.
func (w *wire) wrote(p []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(p) >= len(w.body) {
		w.tail = append(w.tail[:0], p[len(p)-len(w.body):]...)
	} else {
		if keep := len(w.body) - len(p); len(w.tail) > keep {
			w.tail = append(w.tail[:0], w.tail[len(w.tail)-keep:]...)
		}
		w.tail = append(w.tail, p...)
	}
	if bytes.Equal(w.tail, w.body) {
		w.mark()
	}
}

func (c *sendConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.raw.Close()
}

func (c *sendConn) LocalAddr() net.Addr                  { return c.raw.LocalAddr() }
func (c *sendConn) RemoteAddr() net.Addr                 { return c.raw.RemoteAddr() }
func (c *sendConn) SetDeadline(time.Time) error          { return nil }
func (c *sendConn) SetReadDeadline(time.Time) error      { return nil }
func (c *sendConn) SetWriteDeadline(time.Time) error     { return nil }
func (c *sendConn) ConnectionState() tls.ConnectionState { return c.tc.ConnectionState() }

// check validates m and returns its TTL in seconds and its urgency.
func (m Message) check() (int64, Urgency, bool) {
	ttl := m.TTL
	if ttl == 0 {
		ttl = DefaultTTL
	}
	u := m.Urgency
	if u == "" {
		u = UrgencyHigh
	}
	switch {
	case len(m.Payload) > MaxPayload, ttl < time.Second, ttl > MaxTTL, ttl%time.Second != 0:
		return 0, "", false
	case u != UrgencyVeryLow && u != UrgencyLow && u != UrgencyNormal && u != UrgencyHigh:
		return 0, "", false
	case m.Topic != "" && !validTopic(m.Topic):
		return 0, "", false
	}
	return int64(ttl / time.Second), u, true
}

func validTopic(t string) bool {
	if len(t) == 0 || len(t) > TopicLen {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if !('A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// errReplay refuses the transport a second copy of a request whose
// headers were written.
var errReplay = errors.New("webpush: the request was written once")

// Send encrypts m to s and POSTs it once. nil means the push service
// answered 201: accepted, which proves nothing about delivery. Otherwise
// an *Error (CodeGone: delete this subscription version; CodeRateLimited
// and CodeUnavailable carry a bounded After), or ctx's own error if ctx
// ended. Retrying, and minting a new token after CodeUnauthorized, are
// the caller's: Send never sends twice.
func (c *Client) Send(ctx context.Context, s Subscription, m Message) error {
	// Both budgets start here, the record's sealing inside them.
	start, mono := c.opts.Now(), c.mono()
	cctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()
	if s.IsZero() {
		return fail(OpSubscription, CodeSubscription)
	}
	ttl, urgency, ok := m.check()
	if !ok {
		return fail(OpEncrypt, CodeMessage)
	}
	body, err := seal(m.Payload, s)
	if err != nil {
		return fail(OpEncrypt, CodeUnknown)
	}
	auth, err := c.opts.Key.authorization(s.origin(), start, c.opts.Contact)
	if err != nil {
		return fail(OpSign, CodeUnknown)
	}
	// One Send puts the body on the wire at most once. Go's transport may
	// take the request again, through GetBody: HTTP/2 after a
	// REFUSED_STREAM or a GOAWAY, either protocol after a connection
	// turned out unusable. Once the request's headers were written, that
	// would be a second POST behind the caller's back, so GetBody then
	// refuses; and a retry that needs a new connection gets none
	// (errOneConn).
	var wrote atomic.Bool
	w := newWire(body)
	cctx = httptrace.WithClientTrace(cctx, &httptrace.ClientTrace{
		WroteHeaders: func() { wrote.Store(true) },
		WroteRequest: w.wroteRequest,
	})
	// The URL is the allowed host constant and the validated path, never
	// the input reparsed.
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, "https://"+s.part().host+s.part().path, bytes.NewReader(body))
	if err != nil {
		return fail(OpSend, CodeUnknown)
	}
	req.GetBody = func() (io.ReadCloser, error) {
		if wrote.Load() {
			return nil, errReplay
		}
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	h := req.Header
	h.Set("Authorization", auth)
	h.Set("TTL", strconv.FormatInt(ttl, 10))
	h.Set("Urgency", string(urgency))
	if m.Topic != "" {
		h.Set("Topic", m.Topic)
	}
	h.Set("Content-Encoding", "aes128gcm")
	h.Set("Content-Type", "application/octet-stream")
	h.Set("User-Agent", "pneu")
	resp, done, err := c.exchange(cctx, s.part().host, req, w)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errAddress) {
			return fail(OpSend, CodeAddress)
		}
		// exchange has closed the connection: no write can begin after
		// this read.
		if !w.started.Load() {
			return fail(OpSend, CodeNotSent)
		}
		return fail(OpSend, CodeNetwork)
	}
	status, retry := resp.StatusCode, resp.Header.Get("Retry-After")
	code := classify(status)
	if code == "" {
		// Accepted only once the body is all out, within the deadline.
		select {
		case <-w.sent:
		case <-w.lost:
			code = CodeNetwork
		case <-cctx.Done():
			code = CodeNetwork
		}
	}
	// The socket closes before the body does: nothing more is wanted from
	// it, and closing an HTTP/2 body with data buffered writes flow
	// control first, which a stalled socket would hold. The body is never
	// read.
	done()
	resp.Body.Close()
	if code == "" {
		return nil
	}
	if code == CodeNetwork && ctx.Err() != nil {
		return ctx.Err()
	}
	e := &Error{Op: OpSend, Code: code}
	if code == CodeRateLimited || code == CodeUnavailable {
		// A date is read against the clock at the answer; the wait never
		// runs past what is left of this message's lifetime, measured on
		// the monotonic clock from the send's start (the wall clock may
		// step, either way), and never more than the TTL.
		lifetime := time.Duration(ttl) * time.Second
		elapsed := min(max(c.mono().Sub(mono), 0), lifetime)
		e.After = min(retryAfter(retry, c.opts.Now()), lifetime-elapsed)
	}
	return e
}
