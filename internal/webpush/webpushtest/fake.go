// Package webpushtest is an in-process push service for webpush's tests
// (docs/phone.md "Tests"): a TLS server that answers as an allowed push
// host, reached only through webpush's unexported test hook, with a fake
// clock and failures injectable per request. Every request is checked as
// a push service would and further: the VAPID token is verified (ES256
// over the raw R || S, the exact claims, aud the origin, exp within 24
// hours of the fake's clock, k the key the subscription was made under),
// and the body is decrypted with the subscription's private key by a
// decryptor written here, apart from webpush's encryptor, so a mistake
// in one isn't mirrored in the other. Nothing here reaches a network.
package webpushtest

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/webpush"
	"github.com/jmckible/pneu/internal/webpush/internal/testhook"
)

// Epoch is where a Fake's clock starts.
var Epoch = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

// Contact is the VAPID contact the fake's clients use: an invented URL.
const Contact = "https://pneu.example.com/"

// PublicAddr is what the fake's resolver answers by default: a public
// address that passes webpush's check. Nothing dials it; the hook's
// connect goes to the fake's loopback listener whatever the address.
var PublicAddr = netip.MustParseAddr("11.22.33.44")

// MaxBody is the largest body the fake accepts (RFC 8030's minimum a
// push service must take); above it answers 413.
const MaxBody = 4096

// Claims are a VAPID token's claims as the fake read them.
type Claims struct {
	Aud string
	Exp int64
	Sub string
}

// Request is one request the fake answered.
type Request struct {
	Method, Host, Path string
	Proto              string // "HTTP/2.0" or "HTTP/1.1"
	Header             http.Header
	BodyLen            int
	// Plaintext is the decrypted payload (nil if it didn't decrypt), and
	// Padding the zeros after its delimiter.
	Plaintext []byte
	Padding   int
	RS        uint32
	Claims    Claims
	Key       string // the Authorization header's k=
	// Refused says which check failed ("" if all passed); Status is what
	// the fake answered.
	Refused string
	Status  int
}

// Failure is an answer injected in place of the fake's own after its
// checks, for the next Times requests (0 means 1; negative, until
// cleared).
type Failure struct {
	Status     int
	RetryAfter string // a Retry-After header, verbatim
	Location   string // a Location header (a 3xx's target), verbatim
	Body       string // a body, written after the headers
	Trickle    bool   // after the headers, write a byte every 10ms until the client goes
	Drop       bool   // abort the answer: no status at all
	Stall      bool   // hold the request until the client gives up
	Times      int
}

// Sub is a subscription the fake issued, with the private half a real
// browser keeps.
type Sub struct {
	Subscription           webpush.Subscription
	Endpoint, P256DH, Auth string

	priv   *ecdh.PrivateKey
	secret []byte
	appKey string // the applicationServerKey it was made under
}

// Fake is the push service. Its zero value isn't usable; call New.
type Fake struct {
	Clock *Clock
	Key   *webpush.Key // the VAPID key NewClient uses unless told otherwise

	listen func(network, addr string) (net.Listener, error)
	dial   func(ctx context.Context, network, addr string) (net.Conn, error)
	srv    *httptest.Server
	raw    net.Listener // the modes but ModeNormal and the pipe modes
	h2TLS  *tls.Config  // the pipe modes'
	roots  *x509.CertPool
	closed chan struct{}

	mu         sync.Mutex
	subs       map[string]*Sub // path -> sub
	gone       map[string]bool // path -> unsubscribed
	failures   []Failure
	requests   []Request
	addrs      []netip.Addr
	resolveErr error
	dials      []string
	mode       Mode
	streams    int // requests the raw listener saw
	open       int // connections open, server side, either listener
	earlyData  int // DATA bytes ModeEarly201H2 read
	conns      []*Conn
	held       []net.Conn // the raw listener's and the pipe modes', fake's side
}

// Conn is the client's end of a connection it made to the fake: what the
// client itself did with it, whatever the fake has seen.
type Conn struct {
	net.Conn
	mu       sync.Mutex
	deadline time.Time
	closed   time.Time
}

func (c *Conn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *Conn) Close() error {
	err := c.Conn.Close()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed.IsZero() {
		c.closed = time.Now()
	}
	return err
}

// Deadline is the last deadline the client gave the socket.
func (c *Conn) Deadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline
}

// Closed is when the client had closed the socket, zero until it is closed: a
// close still running isn't one.
func (c *Conn) Closed() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Conns are the connections made so far, in order.
func (f *Fake) Conns() []*Conn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*Conn(nil), f.conns...)
}

// New starts a fake, closed when the test ends.
func New(t testing.TB) *Fake {
	t.Helper()
	return start(t, net.Listen, new(net.Dialer).DialContext)
}

// NewOn is New with its listeners on n, for a synctest bubble: made in the
// bubble, its answers and a client's timeouts take no real time.
func NewOn(t testing.TB, n *testmem.Net) *Fake {
	t.Helper()
	return start(t, n.Listen, n.Dial)
}

func start(t testing.TB, listen func(network, addr string) (net.Listener, error),
	dial func(ctx context.Context, network, addr string) (net.Conn, error)) *Fake {
	t.Helper()
	key, err := webpush.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	f := &Fake{
		Clock: NewClock(Epoch), Key: key, closed: make(chan struct{}),
		listen: listen, dial: dial,
		subs: map[string]*Sub{}, gone: map[string]bool{}, addrs: []netip.Addr{PublicAddr},
	}
	cert, roots, err := certFor(webpush.Hosts())
	if err != nil {
		t.Fatal(err)
	}
	f.roots = roots
	ln, err := listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.srv = &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(f.serve)}}
	f.srv.EnableHTTP2 = true
	f.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		switch st {
		case http.StateNew:
			f.opened(1)
		case http.StateClosed, http.StateHijacked:
			f.opened(-1)
		}
	}
	f.srv.StartTLS()
	if err := f.startRaw(cert); err != nil {
		f.srv.Close()
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

// Close stops the server, releasing stalls.
func (f *Fake) Close() {
	select {
	case <-f.closed:
		return
	default:
	}
	f.mu.Lock()
	close(f.closed)
	held := f.held
	f.mu.Unlock()
	f.raw.Close()
	for _, c := range held {
		c.Close()
	}
	f.srv.CloseClientConnections()
	f.srv.Close()
}

// NewClient is a webpush.Client pointed at the fake: its resolver
// answers the fake's addresses, its connect reaches the fake's listener,
// and it trusts the fake's CA. Key defaults to f.Key, Contact to
// Contact, Now to the fake's clock. With Now defaulted, the clock a
// send's elapsed time is read on is the fake's too, so Advance moves
// both; a test that passes its own Now keeps the real monotonic clock
// for elapsed time.
func (f *Fake) NewClient(t testing.TB, opts webpush.Options) *webpush.Client {
	t.Helper()
	if opts.Key == nil {
		opts.Key = f.Key
	}
	if opts.Contact == "" {
		opts.Contact = Contact
	}
	h := testhook.Hooks{Resolve: f.resolve, Connect: f.connect, Roots: f.roots}
	if opts.Now == nil {
		opts.Now = f.Clock.Now
		h.Mono = f.Clock.Now
	}
	c, err := webpush.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	testhook.Install(c, h)
	return c
}

// Resolve sets what the fake's resolver answers for a push host (an
// error with none).
func (f *Fake) Resolve(addrs ...netip.Addr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addrs = addrs
	f.resolveErr = nil
	if len(addrs) == 0 {
		f.resolveErr = errors.New("webpushtest: no such host")
	}
}

// Dials are the addresses connects were asked for, in order.
func (f *Fake) Dials() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dials...)
}

func (f *Fake) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]netip.Addr(nil), f.addrs...), f.resolveErr
}

func (f *Fake) connect(ctx context.Context, network, addr string) (net.Conn, error) {
	f.mu.Lock()
	f.dials = append(f.dials, addr)
	f.mu.Unlock()
	nc, err := f.reach(ctx)
	if err != nil {
		return nil, err
	}
	c := &Conn{Conn: nc}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conns = append(f.conns, c)
	return c, nil
}

func (f *Fake) reach(ctx context.Context) (net.Conn, error) {
	target := f.srv.Listener.Addr().String()
	switch f.Mode() {
	case ModeNormal:
	case ModeStallData, ModeEarly201H2, ModeEarly201H1:
		return f.pipe(f.Mode())
	default:
		target = f.raw.Addr().String()
	}
	return f.dial(ctx, "tcp", target)
}

// Subscribe issues a subscription under f.Key, as a browser would.
func (f *Fake) Subscribe(t testing.TB) *Sub { return f.SubscribeUnder(t, f.Key.PublicKey()) }

// SubscribeUnder issues a subscription under applicationServerKey key
// (base64url): requests whose VAPID k= isn't it are refused 403.
func (f *Fake) SubscribeUnder(t testing.TB, key string) *Sub {
	t.Helper()
	host := webpush.Hosts()[0]
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 16)
	rand.Read(secret)
	token := make([]byte, 96)
	rand.Read(token)
	path := "/" + b64(token)
	s := &Sub{
		Endpoint: "https://" + host + path, P256DH: b64(priv.PublicKey().Bytes()), Auth: b64(secret),
		priv: priv, secret: secret, appKey: key,
	}
	s.Subscription, err = webpush.ParseSubscription(s.Endpoint, s.P256DH, s.Auth)
	if err != nil {
		t.Fatalf("the fake's own subscription was refused: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs[path] = s
	return s
}

// Unsubscribe makes s gone: its pushes answer 410.
func (f *Fake) Unsubscribe(s *Sub) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gone[pathOf(s.Endpoint)] = true
}

// Fail queues fl.
func (f *Fake) Fail(fl Failure) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, fl)
}

// ClearFailures drops every queued failure.
func (f *Fake) ClearFailures() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = nil
}

// Requests are the requests answered so far.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.requests...)
}

func (f *Fake) takeFailure() (Failure, bool) {
	if len(f.failures) == 0 {
		return Failure{}, false
	}
	fl := f.failures[0]
	switch {
	case fl.Times < 0:
	case fl.Times <= 1:
		f.failures = f.failures[1:]
	default:
		f.failures[0].Times--
	}
	return fl, true
}

func pathOf(endpoint string) string {
	rest := strings.TrimPrefix(endpoint, "https://")
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[i:]
	}
	return ""
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	rec := Request{Method: r.Method, Host: r.Host, Path: r.URL.Path, Proto: r.Proto, Header: r.Header.Clone(), BodyLen: len(body)}

	f.mu.Lock()
	sub := f.subs[r.URL.Path]
	gone := f.gone[r.URL.Path]
	now := f.Clock.Now()
	fl, injected := f.takeFailure()
	f.mu.Unlock()

	status := http.StatusCreated
	refuse := func(st int, why string) {
		if rec.Refused == "" {
			rec.Refused, status = why, st
		}
	}
	switch {
	case r.Method != http.MethodPost:
		refuse(http.StatusMethodNotAllowed, "method")
	case sub == nil:
		refuse(http.StatusNotFound, "no such subscription")
	case gone:
		refuse(http.StatusGone, "unsubscribed")
	case len(body) > MaxBody:
		refuse(http.StatusRequestEntityTooLarge, "body over 4096")
	}
	if sub != nil {
		rec.Claims, rec.Key = f.checkVAPID(r, sub, now, refuse)
		f.checkHeaders(r, refuse)
		rec.Plaintext, rec.Padding, rec.RS = decrypt(body, sub, rec.Key, refuse)
	}
	if injected {
		status = fl.Status
	}
	rec.Status = status
	if injected && fl.Drop {
		rec.Status = 0
	}
	f.mu.Lock()
	f.requests = append(f.requests, rec)
	f.mu.Unlock()

	switch {
	case injected && fl.Drop:
		panic(http.ErrAbortHandler)
	case injected && fl.Stall:
		select {
		case <-r.Context().Done():
		case <-f.closed:
		}
		return
	}
	if injected {
		if fl.RetryAfter != "" {
			w.Header().Set("Retry-After", fl.RetryAfter)
		}
		if fl.Location != "" {
			w.Header().Set("Location", fl.Location)
		}
	} else if status == http.StatusCreated {
		w.Header().Set("Location", "/m/"+b64(randBytes(12)))
	}
	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(status)
	if injected {
		io.WriteString(w, fl.Body)
		if fl.Trickle {
			rc := http.NewResponseController(w)
			for {
				if _, err := w.Write([]byte("x")); err != nil || rc.Flush() != nil {
					return
				}
				select {
				case <-r.Context().Done():
					return
				case <-f.closed:
					return
				case <-time.After(10 * time.Millisecond):
				}
			}
		}
	}
}

func (f *Fake) checkHeaders(r *http.Request, refuse func(int, string)) {
	ttl := r.Header.Values("TTL")
	if len(ttl) != 1 || !digits(ttl[0]) {
		refuse(http.StatusBadRequest, "TTL")
	}
	if ce := r.Header.Values("Content-Encoding"); len(ce) != 1 || ce[0] != "aes128gcm" {
		refuse(http.StatusBadRequest, "Content-Encoding")
	}
	if u := r.Header.Values("Urgency"); len(u) > 1 ||
		len(u) == 1 && u[0] != "very-low" && u[0] != "low" && u[0] != "normal" && u[0] != "high" {
		refuse(http.StatusBadRequest, "Urgency")
	}
	if tp := r.Header.Values("Topic"); len(tp) > 1 || len(tp) == 1 && !topicOK(tp[0]) {
		refuse(http.StatusBadRequest, "Topic")
	}
}

func digits(s string) bool {
	if s == "" || len(s) > 10 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func topicOK(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// checkVAPID verifies the Authorization header: "vapid t=<JWT>, k=<key>",
// the JWT's header exactly ES256, its claims exactly aud, exp and sub,
// the signature raw R || S under k, aud this request's origin, exp ahead
// of now by at most 24 hours, sub an https: or mailto: URI, and k the key
// the subscription was made under.
func (f *Fake) checkVAPID(r *http.Request, sub *Sub, now time.Time, refuse func(int, string)) (Claims, string) {
	no := func(why string) (Claims, string) {
		refuse(http.StatusForbidden, "vapid: "+why)
		return Claims{}, ""
	}
	auth := r.Header.Values("Authorization")
	if len(auth) != 1 {
		return no("no Authorization")
	}
	rest, ok := strings.CutPrefix(auth[0], "vapid t=")
	if !ok {
		return no("scheme")
	}
	tok, k, ok := strings.Cut(rest, ", k=")
	if !ok {
		return no("shape")
	}
	kb, err := base64.RawURLEncoding.Strict().DecodeString(k)
	if err != nil || len(kb) != 65 {
		return no("k")
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), kb)
	if err != nil {
		return no("k point")
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return no("JWT parts")
	}
	hb, err1 := base64.RawURLEncoding.Strict().DecodeString(parts[0])
	cb, err2 := base64.RawURLEncoding.Strict().DecodeString(parts[1])
	sig, err3 := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return no("JWT base64url")
	}
	var hdr map[string]any
	if json.Unmarshal(hb, &hdr) != nil || len(hdr) != 2 || hdr["typ"] != "JWT" || hdr["alg"] != "ES256" {
		return no("JWT header")
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(cb, &raw) != nil || len(raw) != 3 {
		return no("claims set")
	}
	var c Claims
	if json.Unmarshal(raw["aud"], &c.Aud) != nil || json.Unmarshal(raw["exp"], &c.Exp) != nil ||
		json.Unmarshal(raw["sub"], &c.Sub) != nil {
		return no("claims types")
	}
	if len(sig) != 64 {
		return no("signature length (not raw R || S)")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return no("signature")
	}
	if c.Aud != "https://"+r.Host {
		return c, refuseAs(refuse, "vapid: aud", k)
	}
	if exp := time.Unix(c.Exp, 0); !exp.After(now) || exp.Sub(now) > 24*time.Hour {
		return c, refuseAs(refuse, "vapid: exp", k)
	}
	if !contactOK(c.Sub) {
		return c, refuseAs(refuse, "vapid: sub", k)
	}
	if k != sub.appKey {
		return c, refuseAs(refuse, "vapid: k isn't the subscription's key", k)
	}
	return c, k
}

// contactOK: an https URL with a host name, or mailto: one address as
// its escapes decode, every escape well formed, no control, space or
// non-ASCII character.
func contactOK(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Hostname() != ""
	case "mailto":
		box, err := url.PathUnescape(u.Opaque)
		if err != nil || strings.ContainsFunc(box, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
			return false
		}
		a, err := mail.ParseAddress(box)
		return err == nil && a.Address == box
	}
	return false
}

func refuseAs(refuse func(int, string), why, k string) string {
	refuse(http.StatusForbidden, why)
	return k
}

// decrypt is RFC 8291 and RFC 8188 from the receiving side: the header,
// the key agreement with the subscription's private key, one record, its
// last non-zero octet the last record's delimiter 0x02, zeros after it.
func decrypt(body []byte, sub *Sub, vapidKey string, refuse func(int, string)) ([]byte, int, uint32) {
	no := func(why string) ([]byte, int, uint32) {
		refuse(http.StatusBadRequest, "body: "+why)
		return nil, 0, 0
	}
	if len(body) < 16+4+1 {
		return no("short header")
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs < 18 {
		return no("rs")
	}
	if idlen != 65 || len(body) < 21+idlen {
		return no("idlen")
	}
	asPub, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	if err != nil {
		return no("keyid point")
	}
	// RFC 8292 section 3.2: the key agreement's key is never the VAPID
	// key.
	if vapidKey != "" && b64(body[21:21+idlen]) == vapidKey {
		return no("keyid is the VAPID key")
	}
	ct := body[21+idlen:]
	if len(ct) < 17 || uint64(len(ct)) > uint64(rs) {
		return no("not exactly one record")
	}
	shared, err := sub.priv.ECDH(asPub)
	if err != nil {
		return no("ecdh")
	}
	// IKM = HKDF(salt=auth, ikm=shared, info="WebPush: info\0"||ua||as, 32)
	info := append([]byte("WebPush: info\x00"), sub.priv.PublicKey().Bytes()...)
	info = append(info, asPub.Bytes()...)
	ikm, err := hkdf.Key(sha256.New, shared, sub.secret, string(info), 32)
	if err != nil {
		return no("hkdf")
	}
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return no("record doesn't open")
	}
	end := len(pt) - 1
	for end >= 0 && pt[end] == 0 {
		end--
	}
	if end < 0 || pt[end] != 0x02 {
		return no("no last-record delimiter")
	}
	return pt[:end], len(pt) - end - 1, rs
}

// --- TLS -------------------------------------------------------------

// certFor is a fresh CA and a leaf for hosts, signed by it.
func certFor(hosts []string) (tls.Certificate, *x509.CertPool, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "webpushtest CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts,
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}, pool, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// TTL is a request's TTL header as a number (-1 if it isn't one).
func (r Request) TTL() int {
	n, err := strconv.Atoi(r.Header.Get("TTL"))
	if err != nil {
		return -1
	}
	return n
}

// String, and Format for every verb, keep a Request out of a test's
// output but for its shape: a failure message must not print a token, an
// endpoint or a payload.
func (r Request) String() string {
	return fmt.Sprintf("webpushtest.Request{%s %s status %d refused %q}", r.Method, r.Host, r.Status, r.Refused)
}
func (r Request) GoString() string           { return r.String() }
func (r Request) Format(f fmt.State, _ rune) { io.WriteString(f, r.String()) }

// MarshalJSON is the String form too, so a Request logged or saved as
// JSON carries no field.
func (r Request) MarshalJSON() ([]byte, error) { return json.Marshal(r.String()) }

// A Sub prints as its host: its endpoint and keys are a browser's
// secrets, synthetic here but printed nowhere all the same.
func (s Sub) String() string               { return "webpushtest.Sub{" + webpush.Hosts()[0] + "}" }
func (s Sub) GoString() string             { return s.String() }
func (s Sub) Format(f fmt.State, _ rune)   { io.WriteString(f, s.String()) }
func (s Sub) MarshalJSON() ([]byte, error) { return json.Marshal(s.String()) }

// A Fake holds every Sub; it prints as its name.
func (f *Fake) String() string              { return "webpushtest.Fake" }
func (f *Fake) Format(st fmt.State, _ rune) { io.WriteString(st, f.String()) }
