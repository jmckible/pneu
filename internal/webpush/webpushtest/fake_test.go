package webpushtest

import (
	"bytes"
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
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The fake is the oracle webpush's tests trust, so its own checks are
// tested here against requests built by hand, apart from webpush: each
// check must refuse what it is there to refuse.

type raw struct {
	aud       string
	exp       time.Time
	sub       string
	header    string // JOSE header
	asn1      bool   // sign with ASN.1 instead of raw R || S
	extra     string // appended inside the claims object
	key       *ecdsa.PrivateKey
	signer    *ecdsa.PrivateKey // signs in key's place when set
	as        *ecdh.PrivateKey  // the key agreement's key; fresh when nil
	delimiter byte
	padFill   byte
	pad       int
	rs        uint32
	idlen     byte
	ce        string
	ttl       string
}

func (f *Fake) rawSend(t *testing.T, s *Sub, r raw) (int, string) {
	t.Helper()
	// The token.
	claims := fmt.Sprintf(`{"aud":%q,"exp":%d,"sub":%q%s}`, r.aud, r.exp.Unix(), r.sub, r.extra)
	input := b64([]byte(r.header)) + "." + b64([]byte(claims))
	sum := sha256.Sum256([]byte(input))
	var sig []byte
	signer := r.key
	if r.signer != nil {
		signer = r.signer
	}
	if r.asn1 {
		sig, _ = ecdsa.SignASN1(rand.Reader, signer, sum[:])
	} else {
		rr, ss, _ := ecdsa.Sign(rand.Reader, signer, sum[:])
		sig = make([]byte, 64)
		rr.FillBytes(sig[:32])
		ss.FillBytes(sig[32:])
	}
	pub, _ := r.key.PublicKey.Bytes()
	auth := "vapid t=" + input + "." + b64(sig) + ", k=" + b64(pub)

	// The body.
	as := r.as
	if as == nil {
		as, _ = ecdh.P256().GenerateKey(rand.Reader)
	}
	salt := randBytes(16)
	shared, _ := as.ECDH(s.priv.PublicKey())
	info := append([]byte("WebPush: info\x00"), s.priv.PublicKey().Bytes()...)
	info = append(info, as.PublicKey().Bytes()...)
	ikm, _ := hkdf.Key(sha256.New, shared, s.secret, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	rec := append([]byte("hello"), r.delimiter)
	rec = append(rec, bytes.Repeat([]byte{r.padFill}, r.pad)...)
	blk, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(blk)
	body := append([]byte{}, salt...)
	body = binary.BigEndian.AppendUint32(body, r.rs)
	body = append(body, r.idlen)
	body = append(body, as.PublicKey().Bytes()...)
	body = gcm.Seal(body, nonce, rec, nil)

	req, _ := http.NewRequest("POST", s.Endpoint, bytes.NewReader(body))
	req.Header.Set("Authorization", auth)
	req.Header.Set("TTL", r.ttl)
	req.Header.Set("Content-Encoding", r.ce)
	hc := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: f.roots},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", f.srv.Listener.Addr().String())
		},
	}}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	rs := f.Requests()
	return resp.StatusCode, rs[len(rs)-1].Refused
}

func TestFakeChecks(t *testing.T) {
	f := New(t)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	pub, _ := key.PublicKey.Bytes()
	s := f.SubscribeUnder(t, b64(pub))
	now := f.Clock.Now()
	good := func() raw {
		return raw{aud: "https://web.push.apple.com", exp: now.Add(12 * time.Hour), sub: Contact,
			header: `{"typ":"JWT","alg":"ES256"}`, key: key, delimiter: 2, pad: 10, rs: 4096, idlen: 65,
			ce: "aes128gcm", ttl: "60"}
	}
	if st, why := f.rawSend(t, s, good()); st != 201 || why != "" {
		t.Fatalf("a good request: %d %q", st, why)
	}
	if got := f.Requests()[0].Plaintext; string(got) != "hello" {
		t.Fatal("didn't decrypt")
	}
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for _, c := range []struct {
		name   string
		mod    func(*raw)
		status int
		why    string
	}{
		{"aud with a path", func(r *raw) { r.aud = s.Endpoint }, 403, "vapid: aud"},
		{"aud another origin", func(r *raw) { r.aud = "https://push.example.com" }, 403, "vapid: aud"},
		{"aud with the port", func(r *raw) { r.aud = "https://web.push.apple.com:443" }, 403, "vapid: aud"},
		{"exp past", func(r *raw) { r.exp = now.Add(-time.Second) }, 403, "vapid: exp"},
		{"exp now", func(r *raw) { r.exp = now }, 403, "vapid: exp"},
		{"exp over 24 hours", func(r *raw) { r.exp = now.Add(24*time.Hour + time.Second) }, 403, "vapid: exp"},
		{"sub not a URI", func(r *raw) { r.sub = "ops" }, 403, "vapid: sub"},
		{"sub https without a host", func(r *raw) { r.sub = "https://" }, 403, "vapid: sub"},
		{"sub https with only a port", func(r *raw) { r.sub = "https://:443" }, 403, "vapid: sub"},
		{"sub mailto without an address", func(r *raw) { r.sub = "mailto:" }, 403, "vapid: sub"},
		{"sub mailto not an address", func(r *raw) { r.sub = "mailto:x" }, 403, "vapid: sub"},
		{"sub mailto with a bad escape", func(r *raw) { r.sub = "mailto:ops%zz@example.com" }, 403, "vapid: sub"},
		{"sub mailto with an encoded newline", func(r *raw) { r.sub = "mailto:ops%0A@example.com" }, 403, "vapid: sub"},
		{"sub mailto with encoded non-ASCII", func(r *raw) { r.sub = "mailto:ops%C3%A9@example.com" }, 403, "vapid: sub"},
		{"sub mailto", func(r *raw) { r.sub = "mailto:ops@example.com" }, 201, ""},
		{"the VAPID key as the key id", func(r *raw) { r.as, _ = key.ECDH() }, 400, "body: keyid is the VAPID key"},
		{"an extra claim", func(r *raw) { r.extra = `,"x":1` }, 403, "vapid: claims set"},
		{"alg none", func(r *raw) { r.header = `{"typ":"JWT","alg":"none"}` }, 403, "vapid: JWT header"},
		{"ASN.1 signature", func(r *raw) { r.asn1 = true }, 403, "vapid: signature length (not raw R || S)"},
		{"another key", func(r *raw) { r.key = other }, 403, "vapid: k isn't the subscription's key"},
		{"signed by another key", func(r *raw) { r.signer = other }, 403, "vapid: signature"},
		{"delimiter 0x01", func(r *raw) { r.delimiter = 1 }, 400, "body: no last-record delimiter"},
		{"padding not zero", func(r *raw) { r.padFill = 7 }, 400, "body: no last-record delimiter"},
		{"two records' worth", func(r *raw) { r.pad = 200; r.rs = 64 }, 400, "body: not exactly one record"},
		{"idlen 64", func(r *raw) { r.idlen = 64 }, 400, "body: idlen"},
		{"rs under 18", func(r *raw) { r.rs = 17 }, 400, "body: rs"},
		{"aesgcm", func(r *raw) { r.ce = "aesgcm" }, 400, "Content-Encoding"},
		{"no TTL", func(r *raw) { r.ttl = "" }, 400, "TTL"},
		{"TTL not a number", func(r *raw) { r.ttl = "-1" }, 400, "TTL"},
	} {
		r := good()
		c.mod(&r)
		if st, why := f.rawSend(t, s, r); st != c.status || why != c.why {
			t.Errorf("%s: %d %q", c.name, st, why)
		}
	}
	// A body over 4096 bytes is too large.
	r := good()
	r.pad = 4096
	if st, _ := f.rawSend(t, s, r); st != 413 {
		t.Errorf("over 4096: %d", st)
	}
	if strings.Contains(fmt.Sprint(f.Requests()[0]), "hello") {
		t.Error("a Request prints its payload")
	}
}

func TestFakeFormatRedacts(t *testing.T) {
	f := New(t)
	s := f.Subscribe(t)
	r := Request{Method: "POST", Host: "web.push.apple.com", Path: pathOf(s.Endpoint), Plaintext: []byte("payload-secret"),
		Header: http.Header{"Authorization": {"vapid t=token-secret"}}}
	secrets := []string{pathOf(s.Endpoint)[1:20], s.P256DH[:20], s.Auth[:12], "payload-secret", "token-secret",
		fmt.Sprintf("%x", s.secret[:6]), fmt.Sprint(s.secret[:4])[1:8]}
	vals := []any{*s, s, r, &r, f, []Sub{*s}, struct{ S Sub }{*s}, struct{ R Request }{r}, []Request{r}}
	for _, v := range vals {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x", "%q"} {
			out := fmt.Sprintf(verb, v)
			for _, sec := range secrets {
				if strings.Contains(out, sec) {
					t.Fatalf("%s of %T prints a secret", verb, v)
				}
			}
		}
		b, err := json.Marshal(v)
		if err != nil {
			continue // json refuses the Fake: nothing printed
		}
		for _, sec := range secrets {
			if strings.Contains(string(b), sec) {
				t.Fatalf("JSON of %T carries a secret", v)
			}
		}
	}
}
