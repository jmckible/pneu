package webpush

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestToken(t *testing.T) {
	k, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	h, err := k.authorization("https://web.push.apple.com", now, "https://pneu.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	rest, ok := strings.CutPrefix(h, "vapid t=")
	if !ok {
		t.Fatal("not the vapid scheme")
	}
	tok, kk, ok := strings.Cut(rest, ", k=")
	if !ok || kk != k.PublicKey() {
		t.Fatal("k= isn't the public key")
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatal("not three parts")
	}
	dec := func(s string) []byte {
		b, err := base64.RawURLEncoding.Strict().DecodeString(s)
		if err != nil {
			t.Fatal("not unpadded base64url")
		}
		return b
	}
	if got := string(dec(parts[0])); got != `{"typ":"JWT","alg":"ES256"}` {
		t.Fatalf("header %s", got)
	}
	want := fmt.Sprintf(`{"aud":"https://web.push.apple.com","exp":%d,"sub":"https://pneu.example.com/"}`, now.Add(12*time.Hour).Unix())
	if got := string(dec(parts[1])); got != want {
		t.Fatalf("claims %s, want %s", got, want)
	}
	sig := dec(parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes, want raw R || S", len(sig))
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), dec(k.PublicKey()))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("signature doesn't verify")
	}
	if ecdsa.VerifyASN1(pub, sum[:], sig) {
		t.Fatal("an ASN.1 signature")
	}
	// Tampered claims don't verify.
	sum2 := sha256.Sum256([]byte(parts[0] + "." + parts[1] + "x"))
	if ecdsa.Verify(pub, sum2[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("verifies anything")
	}
	if TokenLife > MaxTokenLife || MaxTokenLife != 24*time.Hour {
		t.Fatal("exp bound")
	}
}

// A small R or S is still 32 bytes, left-padded: many signatures to see
// one with a leading zero byte.
func TestTokenFixedWidth(t *testing.T) {
	k, _ := GenerateKey()
	for i := 0; i < 600; i++ {
		tok, err := k.token("https://web.push.apple.com", time.Unix(1e9, 0), "https://pneu.example.com/")
		if err != nil {
			t.Fatal(err)
		}
		sig, _ := base64.RawURLEncoding.DecodeString(tok[strings.LastIndexByte(tok, '.')+1:])
		if len(sig) != 64 {
			t.Fatalf("signature of %d bytes", len(sig))
		}
	}
}

func TestKeyPEM(t *testing.T) {
	k, _ := GenerateKey()
	b, err := k.MarshalPEM()
	if err != nil {
		t.Fatal(err)
	}
	k2, err := ParseKey(b)
	if err != nil {
		t.Fatal(err)
	}
	if k2.PublicKey() != k.PublicKey() || k2.Fingerprint() != k.Fingerprint() || k2.Topic("a", "t") != k.Topic("a", "t") {
		t.Fatal("round trip")
	}
	if len(k.PublicKey()) != 87 || len(k.Fingerprint()) != 64 {
		t.Fatal("encodings")
	}
	// It prints as its fingerprint, never the key.
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(verb, k)
		if strings.Contains(out, string(b[30:60])) || strings.Contains(out, fmt.Sprint(k.parts().priv.D)) || len(out) > 40 {
			t.Fatalf("%s: %d bytes", verb, len(out))
		}
	}

	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaDER, _ := x509.MarshalPKCS8PrivateKey(rsaKey)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384DER, _ := x509.MarshalPKCS8PrivateKey(p384)
	sec1, _ := x509.MarshalECPrivateKey(k.parts().priv)
	block := func(typ string, der []byte, h map[string]string) []byte {
		return pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der, Headers: h})
	}
	for name, in := range map[string][]byte{
		"empty":              nil,
		"two blocks":         append(append([]byte{}, b...), b...),
		"trailing data":      append(append([]byte{}, b...), "x"...),
		"leading data":       append([]byte("x\n"), b...),
		"headers":            block("PRIVATE KEY", derOf(t, b), map[string]string{"Proc-Type": "4,ENCRYPTED"}),
		"SEC 1 block":        block("EC PRIVATE KEY", sec1, nil),
		"wrong type":         block("PUBLIC KEY", derOf(t, b), nil),
		"RSA":                block("PRIVATE KEY", rsaDER, nil),
		"P-384":              block("PRIVATE KEY", p384DER, nil),
		"garbage DER":        block("PRIVATE KEY", []byte("not DER"), nil),
		"junk after DER":     block("PRIVATE KEY", append(derOf(t, b), 0x05, 0x00), nil),
		"junk in the key":    block("PRIVATE KEY", innerJunk(t, derOf(t, b)), nil),
		"curve named inside": block("PRIVATE KEY", curveInside(t, derOf(t, b)), nil),
		"over the cap":       append(append([]byte{}, b...), strings.Repeat("\n", MaxKeyFile)...),
	} {
		if _, err := ParseKey(in); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "BEGIN") {
			t.Errorf("%s: the error quotes the input", name)
		}
	}
}

// innerJunk lengthens the PKCS #8 privateKey OCTET STRING by two bytes of
// junk after the SEC 1 key it holds, fixing up both lengths: the outer
// object is still consumed whole, so only the canonical comparison sees
// it.
func innerJunk(t *testing.T, der []byte) []byte {
	t.Helper()
	// Our DER: 30 81 87 | 02 01 00 | 30 13 ... | 04 6d <ECPrivateKey>.
	if der[0] != 0x30 || der[1] != 0x81 {
		t.Fatalf("unexpected PKCS #8 shape % x", der[:4])
	}
	i := 3 + 3 + 2 + int(der[7]) // past version and algorithm
	if der[i] != 0x04 || der[i+1] >= 0x80 {
		t.Fatalf("unexpected OCTET STRING % x", der[i:i+2])
	}
	out := append([]byte{}, der...)
	out[2] += 2
	out[i+1] += 2
	return append(out, 0x05, 0x00)
}

// curveInside re-encodes the key with the SEC 1 key naming its curve as
// well as the algorithm: valid DER the parser accepts, but not what
// MarshalPEM writes, so only the canonical comparison refuses it.
func curveInside(t *testing.T, der []byte) []byte {
	t.Helper()
	var outer struct {
		Version    int
		Algo       pkix.AlgorithmIdentifier
		PrivateKey []byte
	}
	var inner struct {
		Version       int
		PrivateKey    []byte
		NamedCurveOID asn1.ObjectIdentifier `asn1:"optional,explicit,tag:0"`
		PublicKey     asn1.BitString        `asn1:"optional,explicit,tag:1"`
	}
	if _, err := asn1.Unmarshal(der, &outer); err != nil {
		t.Fatal(err)
	}
	if _, err := asn1.Unmarshal(outer.PrivateKey, &inner); err != nil || inner.NamedCurveOID != nil {
		t.Fatalf("unexpected SEC 1 shape: %v", err)
	}
	inner.NamedCurveOID = asn1.ObjectIdentifier{1, 2, 840, 10045, 3, 1, 7}
	var err error
	if outer.PrivateKey, err = asn1.Marshal(inner); err != nil {
		t.Fatal(err)
	}
	out, err := asn1.Marshal(outer)
	if err != nil {
		t.Fatal(err)
	}
	if k, err := x509.ParsePKCS8PrivateKey(out); err != nil || k.(*ecdsa.PrivateKey) == nil {
		t.Fatalf("the parser refuses the re-encoding: %v", err)
	}
	return out
}

func derOf(t *testing.T, b []byte) []byte {
	blk, _ := pem.Decode(b)
	if blk == nil {
		t.Fatal("pem")
	}
	return blk.Bytes
}

func TestLoadOrCreateKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "phone")
	k, err := LoadOrCreateKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(dir, KeyFile))
	if err != nil || fi.Mode() != 0o600 {
		t.Fatalf("key file mode %v", fi.Mode())
	}
	di, _ := os.Lstat(dir)
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode())
	}
	k2, err := LoadOrCreateKey(dir)
	if err != nil || k2.Fingerprint() != k.Fingerprint() {
		t.Fatal("a second load made a new key")
	}
	var names []string
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{KeyLockFile, KeyFile}) {
		t.Fatalf("%d files left in the directory", len(names))
	}

	path := filepath.Join(dir, KeyFile)
	t.Run("group-readable file", func(t *testing.T) {
		os.Chmod(path, 0o640)
		defer os.Chmod(path, 0o600)
		if _, err := LoadOrCreateKey(dir); err == nil {
			t.Fatal("loaded a 0640 key")
		}
	})
	t.Run("directory not 0700", func(t *testing.T) {
		os.Chmod(dir, 0o750)
		defer os.Chmod(dir, 0o700)
		if _, err := LoadOrCreateKey(dir); err == nil {
			t.Fatal("loaded from a 0750 directory")
		}
	})
	t.Run("symlinked file", func(t *testing.T) {
		d2 := filepath.Join(t.TempDir(), "phone")
		os.Mkdir(d2, 0o700)
		if err := os.Symlink(path, filepath.Join(d2, KeyFile)); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateKey(d2); err == nil {
			t.Fatal("followed a symlink")
		}
	})
	t.Run("a symlink that stays in the directory", func(t *testing.T) {
		// os.Root follows one; the Lstats refuse it.
		d2 := filepath.Join(t.TempDir(), "phone")
		os.Mkdir(d2, 0o700)
		b, _ := os.ReadFile(path)
		os.WriteFile(filepath.Join(d2, "other.pem"), b, 0o600)
		if err := os.Symlink("other.pem", filepath.Join(d2, KeyFile)); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateKey(d2); err == nil {
			t.Fatal("followed a symlink within the directory")
		}
	})
	t.Run("symlinked directory", func(t *testing.T) {
		d2 := filepath.Join(t.TempDir(), "phone")
		if err := os.Symlink(dir, d2); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateKey(d2); err == nil {
			t.Fatal("followed a symlinked directory")
		}
	})
	t.Run("a stale temp copy is removed", func(t *testing.T) {
		d2 := filepath.Join(t.TempDir(), "phone")
		os.Mkdir(d2, 0o700)
		stale := filepath.Join(d2, ".vapid-123456")
		os.WriteFile(stale, []byte("a crashed run's key"), 0o600)
		k3, err := LoadOrCreateKey(d2)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(stale); err == nil {
			t.Fatal("the stale copy is still there")
		}
		os.WriteFile(stale, []byte("again"), 0o600)
		if k4, err := LoadOrCreateKey(d2); err != nil || k4.Fingerprint() != k3.Fingerprint() {
			t.Fatal("a load with a stale copy")
		}
		if _, err := os.Lstat(stale); err == nil {
			t.Fatal("a load left the stale copy")
		}
	})
	t.Run("cleanup stays in the directory and takes regular files alone", func(t *testing.T) {
		base := t.TempDir()
		// A glob would read "phone[1]" as a pattern matching "phone1".
		d2 := filepath.Join(base, "phone[1]")
		os.Mkdir(d2, 0o700)
		sibling := filepath.Join(base, "phone1")
		os.Mkdir(sibling, 0o700)
		victim := filepath.Join(sibling, ".vapid-victim")
		os.WriteFile(victim, []byte("not ours to remove"), 0o600)
		outside := filepath.Join(base, "outside")
		os.WriteFile(outside, []byte("a symlink's target"), 0o600)
		link := filepath.Join(d2, ".vapid-link")
		os.Symlink(outside, link)
		sub := filepath.Join(d2, ".vapid-dir")
		os.Mkdir(sub, 0o700)
		stale := filepath.Join(d2, ".vapid-stale")
		os.WriteFile(stale, []byte("a crashed run's key"), 0o600)
		if _, err := LoadOrCreateKey(d2); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{victim, outside, link, sub} {
			if _, err := os.Lstat(p); err != nil {
				t.Fatalf("%s was removed", filepath.Base(p))
			}
		}
		if _, err := os.Lstat(stale); err == nil {
			t.Fatal("the stale copy is still there")
		}
	})
	t.Run("concurrent first runs end with one key", func(t *testing.T) {
		d2 := filepath.Join(t.TempDir(), "phone")
		os.Mkdir(d2, 0o700)
		const n = 8
		fps := make(chan string, n)
		errs := make(chan error, n)
		for range n {
			go func() {
				k, err := LoadOrCreateKey(d2)
				if err != nil {
					errs <- err
					return
				}
				fps <- k.Fingerprint()
			}()
		}
		var first string
		for range n {
			select {
			case err := <-errs:
				t.Fatalf("a concurrent first run failed: %v", err)
			case fp := <-fps:
				if first == "" {
					first = fp
				} else if fp != first {
					t.Fatal("two keys")
				}
			}
		}
		names, _ := os.ReadDir(d2)
		for _, e := range names {
			if strings.HasPrefix(e.Name(), tempPrefix) {
				t.Fatal("a temp file left behind")
			}
		}
	})
	t.Run("the directory swapped while another holds the lock", func(t *testing.T) {
		base := t.TempDir()
		d2 := filepath.Join(base, "phone")
		os.Mkdir(d2, 0o700)
		// Another process holds the lock (flock is per open file, so this
		// open stands in for one).
		lf, err := os.OpenFile(filepath.Join(d2, KeyLockFile), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		waiting := make(chan struct{})
		testLockWait = func() { close(waiting) }
		defer func() { testLockWait = nil }()
		type result struct {
			k   *Key
			err error
		}
		done := make(chan result, 1)
		go func() {
			k, err := LoadOrCreateKey(d2)
			done <- result{k, err}
		}()
		select {
		case <-waiting:
		case <-time.After(5 * time.Second):
			t.Fatal("the load never waited for the lock")
		}
		// The path now names another directory, holding another's temp
		// file.
		old := filepath.Join(base, "phone.old")
		if err := os.Rename(d2, old); err != nil {
			t.Fatal(err)
		}
		os.Mkdir(d2, 0o700)
		other := filepath.Join(d2, ".vapid-another")
		os.WriteFile(other, []byte("another process's key, mid-write"), 0o600)
		theirs, _ := GenerateKey()
		tb, _ := theirs.MarshalPEM()
		os.WriteFile(filepath.Join(d2, KeyFile), tb, 0o600)
		syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)
		lf.Close()

		r := <-done
		if r.err != nil {
			t.Fatal(r.err)
		}
		if _, err := os.Lstat(other); err != nil {
			t.Fatal("the replacement's temp file was removed")
		}
		if r.k.Fingerprint() == theirs.Fingerprint() {
			t.Fatal("the replacement's key was read")
		}
		if b, _ := os.ReadFile(filepath.Join(d2, KeyFile)); !bytes.Equal(b, tb) {
			t.Fatal("the replacement's key changed")
		}
		b, err := os.ReadFile(filepath.Join(old, KeyFile))
		if err != nil {
			t.Fatal("no key in the directory that was checked and locked")
		}
		if k, err := ParseKey(b); err != nil || k.Fingerprint() != r.k.Fingerprint() {
			t.Fatal("the key returned isn't the one written")
		}
	})
	t.Run("a directory swapped for a symlink before it is opened", func(t *testing.T) {
		base := t.TempDir()
		d2 := filepath.Join(base, "phone")
		other := filepath.Join(base, "other")
		os.Mkdir(other, 0o700)
		os.Symlink(other, d2)
		if _, err := openDir(d2); err == nil {
			t.Fatal("opened a directory through a symlink")
		}
	})
	t.Run("the lock file is held to its shape", func(t *testing.T) {
		d2 := filepath.Join(t.TempDir(), "phone")
		os.Mkdir(d2, 0o700)
		os.Symlink(filepath.Join(d2, "elsewhere"), filepath.Join(d2, KeyLockFile))
		if _, err := LoadOrCreateKey(d2); err == nil {
			t.Fatal("locked through a symlink")
		}
	})
	t.Run("a FIFO in the key's place doesn't hang the load", func(t *testing.T) {
		d2 := filepath.Join(t.TempDir(), "phone")
		os.Mkdir(d2, 0o700)
		if err := syscall.Mkfifo(filepath.Join(d2, KeyFile), 0o600); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := LoadOrCreateKey(d2); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("loaded a FIFO")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the load hung on a FIFO")
		}
	})
	t.Run("unreadable key is refused, never replaced", func(t *testing.T) {
		d2 := filepath.Join(t.TempDir(), "phone")
		os.Mkdir(d2, 0o700)
		p2 := filepath.Join(d2, KeyFile)
		os.WriteFile(p2, []byte("not a key"), 0o600)
		if _, err := LoadOrCreateKey(d2); err == nil {
			t.Fatal("accepted garbage")
		}
		if b, _ := os.ReadFile(p2); string(b) != "not a key" {
			t.Fatal("replaced a key it couldn't read")
		}
	})
}

func TestTopic(t *testing.T) {
	k, _ := GenerateKey()
	k2, _ := GenerateKey()
	tp := k.Topic("work", "0000000000001234")
	if len(tp) != TopicLen || !validTopic(tp) {
		t.Fatalf("topic of %d characters", len(tp))
	}
	if tp != k.Topic("work", "0000000000001234") {
		t.Fatal("not deterministic")
	}
	if tp == k2.Topic("work", "0000000000001234") {
		t.Fatal("the same under another key")
	}
	if k.Topic("a", "bc") == k.Topic("ab", "c") {
		t.Fatal("account and thread run together")
	}
	if strings.Contains(tp, "work") {
		t.Fatal("not opaque")
	}
}

func TestValidContact(t *testing.T) {
	for s, ok := range map[string]bool{
		"https://pneu.example.com/":                  true,
		"https://pneu.example.com":                   true,
		"https://example.com/pneu":                   true,
		"mailto:ops@example.com":                     true,
		"":                                           false,
		"http://pneu.example.com/":                   false,
		"pneu.example.com":                           false,
		"https://":                                   false,
		"https://u@pneu.example.com/":                false,
		"https://pneu.example.com/#x":                false,
		"https://pneu.example.com/ x":                false,
		"https://pneu.example.com/\n":                false,
		"https://pneu.example.com/é":                 false,
		"mailto:":                                    false,
		"mailto:@example.com":                        false,
		"mailto:ops@":                                false,
		"mailto:ops@example.com?subject=x":           false,
		"https://:443":                               false,
		"https://:443/":                              false,
		"https://:":                                  false,
		"https://pneu.example.com:443/":              false,
		"https://[::1]:8443/":                        false,
		"mailto:x":                                   false,
		"mailto:a@b@c":                               false,
		"mailto:<ops@example.com>":                   false,
		"mailto:?":                                   false,
		"mailto:ops%zz@example.com":                  false,
		"mailto:ops%4@example.com":                   false,
		"mailto:ops@example.com%":                    false,
		"mailto:ops%41@example.com":                  true,
		"mailto:ops%0A@example.com":                  false,
		"mailto:ops%00@example.com":                  false,
		"mailto:ops%20x@example.com":                 false,
		"mailto:ops%7F@example.com":                  false,
		"mailto:ops%C3%A9@example.com":               false,
		"mailto:ops@example.com%0D%0A":               false,
		"mailto:%3Cops@example.com%3E":               false,
		"mailto:Ops%20%3Cops@example.com%3E":         false,
		"javascript:alert(1)":                        false,
		"https://" + strings.Repeat("a", MaxContact): false,
	} {
		if validContact(s) != ok {
			t.Errorf("validContact(%q) = %v", s, !ok)
		}
	}
}

// TestZeroKey: the zero Key, and a nil one, give defined results.
func TestZeroKey(t *testing.T) {
	for _, k := range []*Key{{}, nil} {
		if k.PublicKey() != "" || k.Fingerprint() != "" || k.Topic("a", "t") != "" {
			t.Fatal("a zero key's accessors")
		}
		if b, err := k.MarshalPEM(); err == nil || b != nil {
			t.Fatal("a zero key marshalled")
		}
		if _, err := k.authorization("https://web.push.apple.com", time.Now(), "https://pneu.example.com/"); err == nil {
			t.Fatal("a zero key signed")
		}
		if _, err := New(Options{Key: k, Contact: "https://pneu.example.com/"}); err == nil {
			t.Fatal("New took a zero key")
		}
	}
	if fmt.Sprint(Key{}) != "webpush.Key{}" {
		t.Fatal("the zero key's print")
	}
}
