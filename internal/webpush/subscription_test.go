package webpush

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

// goodSub is a valid subscription's three parts.
func goodSub(t *testing.T) (endpoint, p256dh, auth string) {
	t.Helper()
	for {
		k, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		a := make([]byte, 16)
		rand.Read(a)
		p256dh, auth = b64(k.PublicKey().Bytes()), b64(a)
		if strings.ContainsAny(p256dh, "-_") && strings.ContainsAny(auth, "-_") {
			return "https://web.push.apple.com/QGuQyavXutnMH7ChGwG5Cd6pB3ewrVk7ezo0ac7pi_3mi99ElgtyYmgD3j2Vv8h-yMhRZ1y",
				p256dh, auth
		}
	}
}

func TestParseSubscriptionAccepts(t *testing.T) {
	e, p, a := goodSub(t)
	for _, ep := range []string{
		e,
		"https://web.push.apple.com/a",
		"https://web.push.apple.com/a/b.c~d_e-f",
		"https://web.push.apple.com/" + strings.Repeat("A", MaxEndpoint-len("https://web.push.apple.com/")),
	} {
		s, err := ParseSubscription(ep, p, a)
		if err != nil {
			t.Fatalf("refused a valid endpoint of %d bytes: %v", len(ep), err)
		}
		if s.Endpoint() != ep || s.P256DH() != p || s.Auth() != a || s.Host() != "web.push.apple.com" || s.IsZero() {
			t.Fatal("parts not kept exactly")
		}
		if s.origin() != "https://web.push.apple.com" {
			t.Fatal("origin")
		}
	}
}

// TestParseSubscriptionRefuses is the hostile table: one case for each
// refusal. A subscription comes from a page, so each is a request pneu
// would otherwise have made somewhere it shouldn't.
func TestParseSubscriptionRefuses(t *testing.T) {
	e, p, a := goodSub(t)
	path := strings.TrimPrefix(e, "https://web.push.apple.com")
	pt, _ := base64.RawURLEncoding.DecodeString(p)
	offCurve := append([]byte{4}, make([]byte, 64)...)
	offCurve[64] = 1
	hybrid := append([]byte{6}, pt[1:]...)
	ab, _ := base64.RawURLEncoding.DecodeString(a)

	for _, c := range []struct{ name, endpoint, p256dh, auth string }{
		// The endpoint: scheme.
		{"http", "http://web.push.apple.com" + path, p, a},
		{"scheme upper case", "HTTPS://web.push.apple.com" + path, p, a},
		{"no scheme", "//web.push.apple.com" + path, p, a},
		{"wss", "wss://web.push.apple.com" + path, p, a},
		{"one slash", "https:/web.push.apple.com" + path, p, a},
		{"three slashes", "https:///web.push.apple.com" + path, p, a},
		// The host.
		{"another host", "https://push.example.com" + path, p, a},
		{"a suffix of the host", "https://evil.web.push.apple.com" + path, p, a},
		{"the host as a prefix", "https://web.push.apple.com.example.com" + path, p, a},
		{"host upper case", "https://WEB.push.apple.com" + path, p, a},
		{"trailing dot", "https://web.push.apple.com." + path, p, a},
		{"an IP literal", "https://203.0.113.7" + path, p, a},
		{"an IPv6 literal", "https://[::1]" + path, p, a},
		{"loopback name", "https://localhost" + path, p, a},
		{"userinfo", "https://user@web.push.apple.com" + path, p, a},
		{"userinfo with the host", "https://web.push.apple.com@evil.example.com" + path, p, a},
		{"userinfo and password", "https://u:p@web.push.apple.com" + path, p, a},
		{"port 443", "https://web.push.apple.com:443" + path, p, a},
		{"another port", "https://web.push.apple.com:8443" + path, p, a},
		{"empty port", "https://web.push.apple.com:" + path, p, a},
		{"no path", "https://web.push.apple.com", p, a},
		{"root path", "https://web.push.apple.com/", p, a},
		{"backslash", "https://web.push.apple.com\\" + path[1:], p, a},
		{"host percent-encoded", "https://web%2Epush.apple.com" + path, p, a},
		// The path.
		{"query", e + "?x=1", p, a},
		{"empty query", e + "?", p, a},
		{"fragment", e + "#x", p, a},
		{"percent-encoding", "https://web.push.apple.com/a%2Fb", p, a},
		{"dot segment", "https://web.push.apple.com/a/./b", p, a},
		{"dot-dot segment", "https://web.push.apple.com/a/../b", p, a},
		{"only dot-dot", "https://web.push.apple.com/..", p, a},
		{"empty segment", "https://web.push.apple.com/a//b", p, a},
		{"trailing slash", e + "/", p, a},
		{"semicolon", e + ";x", p, a},
		{"at in path", e + "@x", p, a},
		{"colon in path", e + ":x", p, a},
		{"plus in path", e + "+x", p, a},
		{"equals in path", e + "=", p, a},
		{"space", e + " x", p, a},
		{"tab", e + "\tx", p, a},
		{"newline", e + "\nx", p, a},
		{"CR", e + "\r", p, a},
		{"NUL", e + "\x00", p, a},
		{"DEL", e + "\x7f", p, a},
		{"non-ASCII", e + "é", p, a},
		{"fullwidth host", "https://web.push.apple．com" + path, p, a},
		{"too long", "https://web.push.apple.com/" + strings.Repeat("A", MaxEndpoint), p, a},
		{"empty", "", p, a},
		// p256dh.
		{"p256dh empty", e, "", a},
		{"p256dh padded", e, p + "=", a},
		{"p256dh standard alphabet", e, stdAlphabet(p), a},
		{"p256dh with a newline", e, p[:40] + "\n" + p[40:], a},
		{"p256dh with a space", e, p[:40] + " " + p[40:], a},
		{"p256dh short", e, p[:len(p)-1], a},
		{"p256dh long", e, p + "A", a},
		{"p256dh non-canonical last character", e, nonCanonical(p), a},
		{"p256dh compressed point", e, b64(compress(pt)), a},
		{"p256dh hybrid form", e, b64(hybrid), a},
		{"p256dh off the curve", e, b64(offCurve), a},
		{"p256dh all zeros", e, b64(make([]byte, 65)), a},
		{"p256dh infinity", e, b64([]byte{0}), a},
		{"p256dh a P-384 point", e, b64(p384()), a},
		// auth.
		{"auth empty", e, p, ""},
		{"auth padded", e, p, a + "=="},
		{"auth short", e, p, b64(ab[:15])},
		{"auth long", e, p, b64(append(ab, 0))},
		{"auth non-canonical", e, p, nonCanonical(a)},
		{"auth with a newline", e, p, a[:10] + "\n" + a[10:]},
		{"auth standard alphabet", e, p, stdAlphabet(a)},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, err := ParseSubscription(c.endpoint, c.p256dh, c.auth)
			if err == nil || CodeOf(err) != CodeSubscription || !s.IsZero() {
				t.Fatalf("accepted (code %q)", CodeOf(err))
			}
			// The error names nothing of the input.
			if msg := err.Error(); msg != "webpush: subscription: subscription" {
				t.Fatalf("error says %d bytes more than its code", len(msg))
			}
		})
	}
}

// stdAlphabet is s in base64's standard alphabet: a valid value written
// with + and / (goodSub makes sure there is one to change).
func stdAlphabet(s string) string {
	return strings.NewReplacer("-", "+", "_", "/").Replace(s)
}

// nonCanonical changes the last character to one that decodes to the
// same bytes with non-zero trailing bits.
func nonCanonical(s string) string {
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	i := strings.IndexByte(alpha, s[len(s)-1])
	return s[:len(s)-1] + string(alpha[i|1])
}

// compress is the point's SEC 1 compressed form: 0x02 or 0x03 by y's
// parity, then x.
func compress(pt []byte) []byte {
	return append([]byte{2 | pt[64]&1}, pt[1:33]...)
}

func p384() []byte {
	k, _ := ecdh.P384().GenerateKey(rand.Reader)
	return k.PublicKey().Bytes()
}

func TestSubscriptionPrintsNoSecret(t *testing.T) {
	e, p, a := goodSub(t)
	s, err := ParseSubscription(e, p, a)
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		out := fmt.Sprintf(verb, s)
		if strings.Contains(out, "QGuQ") || strings.Contains(out, p[:20]) || strings.Contains(out, a[:10]) {
			t.Fatalf("%s prints a secret", verb)
		}
	}
	for _, verb := range []string{"%v", "%+v", "%#v"} {
		out := fmt.Sprintf(verb, struct{ S Subscription }{s})
		if strings.Contains(out, "QGuQ") || strings.Contains(out, p[:20]) {
			t.Fatalf("%s of a struct holding one prints a secret", verb)
		}
	}
}

func TestSubscriptionEqual(t *testing.T) {
	e, p, a := goodSub(t)
	s1, _ := ParseSubscription(e, p, a)
	s2, _ := ParseSubscription(e, p, a)
	_, p2, a2 := goodSub(t)
	s3, _ := ParseSubscription(e, p2, a2)
	if !s1.Equal(s2) || s1.Equal(s3) || s1.Equal(Subscription{}) || (Subscription{}).Equal(Subscription{}) {
		t.Fatal("Equal")
	}
}
