package webpush

import (
	"crypto/ecdh"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
)

// hosts are the push services pneu will POST to. A phone here is an
// iPhone, so the list is Apple's alone (docs/phone.md P1: recalled, not
// yet seen on a device; the first real subscription settles it). It is a
// constant on purpose: a subscription is attacker-influenced input, and
// no config, environment or test can add a host to it.
var hosts = [...]string{"web.push.apple.com"}

// Hosts is a copy of the push hosts pneu will POST to.
func Hosts() []string { return slices.Clone(hosts[:]) }

func allowedHost(h string) bool { return slices.Contains(hosts[:], h) }

// Bounds on a subscription as the browser hands it over.
const (
	MaxEndpoint = 2048
	authLen     = 16
	pointLen    = 65 // an uncompressed P-256 point
)

// Subscription is a browser's push subscription, validated. Only
// ParseSubscription makes one; the zero value is refused by Send. It
// prints as its host alone: an endpoint is a capability (whoever holds it
// can make the phone show a notification), and the keys are the phone's.
// Its parts sit behind an unexported pointer to a pointer, as Key's do
// (which says why): held in another type's unexported field it prints as
// an address under every verb, and encoding/json sees no field.
type Subscription struct {
	h **subParts
}

type subParts struct {
	endpoint string // exactly as given, and as sent
	host     string // one of hosts
	path     string
	p256dh   string
	auth     string
	key      *ecdh.PublicKey
	secret   [authLen]byte
}

// ParseSubscription checks a subscription's three parts and returns it,
// or an *Error{OpSubscription, CodeSubscription}; anything out of shape
// is refused, never cleaned:
//
//   - endpoint: at most MaxEndpoint bytes of printable ASCII, exactly
//     "https://" + a host on the list + a path of unreserved characters in
//     non-empty segments (none "." or ".."): no userinfo, no port (":443"
//     included), no query, no fragment, no percent-encoding, and
//     net/url reading it back as the same URL;
//   - p256dh: base64url without padding, canonical, 65 bytes, an
//     uncompressed point on P-256;
//   - auth: base64url without padding, canonical, 16 bytes.
func ParseSubscription(endpoint, p256dh, auth string) (Subscription, error) {
	bad := func() (Subscription, error) { return Subscription{}, fail(OpSubscription, CodeSubscription) }
	host, path, ok := parseEndpoint(endpoint)
	if !ok {
		return bad()
	}
	pt, ok := decodeB64(p256dh, pointLen)
	if !ok || pt[0] != 0x04 {
		return bad()
	}
	key, err := ecdh.P256().NewPublicKey(pt)
	if err != nil {
		return bad()
	}
	sec, ok := decodeB64(auth, authLen)
	if !ok {
		return bad()
	}
	p := &subParts{endpoint: endpoint, host: host, path: path, p256dh: p256dh, auth: auth, key: key}
	copy(p.secret[:], sec)
	return Subscription{h: &p}, nil
}

// parseEndpoint is the endpoint's host and path, if it is one pneu will
// POST to. The string is read by hand, then net/url must agree: the
// request is built from the host constant and this path, never from what
// a parser made of the input.
func parseEndpoint(raw string) (host, path string, ok bool) {
	if len(raw) == 0 || len(raw) > MaxEndpoint {
		return "", "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] <= ' ' || raw[i] >= 0x7f {
			return "", "", false
		}
	}
	rest, ok := strings.CutPrefix(raw, "https://")
	if !ok {
		return "", "", false
	}
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return "", "", false
	}
	host, path = rest[:slash], rest[slash:]
	if !allowedHost(host) || !validPath(path) {
		return "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != host || u.User != nil || u.Opaque != "" ||
		u.Path != path || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" || u.Port() != "" || u.String() != raw {
		return "", "", false
	}
	return host, path, true
}

// validPath: "/" then one or more non-empty segments of RFC 3986
// unreserved characters, none of them "." or "..".
func validPath(p string) bool {
	if len(p) < 2 || p[0] != '/' {
		return false
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for i := 0; i < len(seg); i++ {
			if !unreserved(seg[i]) {
				return false
			}
		}
	}
	return true
}

func unreserved(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

// decodeB64 decodes unpadded base64url of exactly n bytes, refusing any
// other character (Go's decoder skips CR and LF), padding, and a
// non-canonical last character.
func decodeB64(s string, n int) ([]byte, bool) {
	if len(s) != base64.RawURLEncoding.EncodedLen(n) {
		return nil, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return nil, false
		}
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != n {
		return nil, false
	}
	return b, true
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// Endpoint is the endpoint exactly as given. A capability: store it as a
// secret (0600, never logged).
// The zero Subscription's parts are all empty.
func (s Subscription) Endpoint() string { return s.part().endpoint }

// P256DH and Auth are the subscription's keys exactly as given.
func (s Subscription) P256DH() string { return s.part().p256dh }
func (s Subscription) Auth() string   { return s.part().auth }

// Host is the endpoint's push host, the one part that may be logged.
func (s Subscription) Host() string { return s.part().host }

// part is s's parts, empty ones for the zero value.
func (s Subscription) part() *subParts {
	if s.h == nil || *s.h == nil {
		return &subParts{}
	}
	return *s.h
}

// IsZero: not a subscription ParseSubscription returned.
func (s Subscription) IsZero() bool { return s.part().key == nil }

// Equal: the same endpoint and keys (the page re-sending its current
// subscription is a no-op). Constant time in the keys.
func (s Subscription) Equal(o Subscription) bool {
	if s.IsZero() || o.IsZero() {
		return false
	}
	a, b := s.part(), o.part()
	return a.endpoint == b.endpoint &&
		subtle.ConstantTimeCompare([]byte(a.p256dh), []byte(b.p256dh)) == 1 &&
		subtle.ConstantTimeCompare(a.secret[:], b.secret[:]) == 1
}

// origin is the endpoint's origin as RFC 8292's aud wants it (RFC 6454
// serialization: no default port, and the endpoint has no other).
func (s Subscription) origin() string { return "https://" + s.part().host }

func (s Subscription) String() string {
	if s.IsZero() {
		return "webpush.Subscription{}"
	}
	return "webpush.Subscription{" + s.part().host + "}"
}
func (s Subscription) GoString() string { return s.String() }

// Format prints the host alone for every verb (%d or %x would otherwise
// walk the fields).
func (s Subscription) Format(f fmt.State, verb rune) { io.WriteString(f, s.String()) }
