package webpush

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jmckible/pneu/internal/peer"
)

// KeyFile is the VAPID key's file in the phone directory
// ($XDG_STATE_HOME/pneu/phone), and MaxKeyFile its cap.
const (
	KeyFile    = "vapid.pem"
	MaxKeyFile = 4 << 10
)

// tempPrefix starts the name of a key being written (os.CreateTemp's
// pattern adds the random rest); nothing else in the directory starts
// with it. KeyLockFile serializes making the key and removing stale temp
// files; it is never replaced or removed.
const (
	tempPrefix  = ".vapid-"
	KeyLockFile = "vapid.lock"
	lockWait    = 10 * time.Second
)

// Token lifetimes (RFC 8292 section 2: exp at most 24 hours out).
const (
	TokenLife    = 12 * time.Hour
	MaxTokenLife = 24 * time.Hour
)

// Key is the server's VAPID key: P-256, it signs VAPID tokens, and the
// topic key is derived from it (Topic). The key agreement uses a fresh
// key every message, never this one. It prints as its fingerprint.
//
// Its parts sit behind an unexported pointer to a pointer. fmt calls no
// method on an unexported field, so a Key held in another type's
// unexported field is printed by reflection: a pointer there prints as an
// address, but under a verb a pointer doesn't take (%s, %q) fmt prints it
// again with %v as if at the top level, where a pointer to a struct shows
// the struct; a pointer to a pointer shows an address either way.
// encoding/json sees no field.
type Key struct {
	h **keyParts
}

// parts is k's parts, nil for the zero Key.
func (k *Key) parts() *keyParts {
	if k == nil || k.h == nil {
		return nil
	}
	return *k.h
}

type keyParts struct {
	priv   *ecdsa.PrivateKey
	pub    []byte // uncompressed point
	topicK []byte
}

// GenerateKey makes a new VAPID key.
func GenerateKey() (*Key, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	return newKey(priv)
}

func newKey(priv *ecdsa.PrivateKey) (*Key, error) {
	if priv.Curve != elliptic.P256() {
		return nil, errors.New("webpush: key: not P-256")
	}
	pub, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, errors.New("webpush: key: bad public key")
	}
	scalar, err := priv.Bytes()
	if err != nil {
		return nil, errors.New("webpush: key: bad private key")
	}
	tk, err := hkdf.Key(sha256.New, scalar, nil, topicInfo, 32)
	if err != nil {
		return nil, err
	}
	p := &keyParts{priv: priv, pub: pub, topicK: tk}
	return &Key{h: &p}, nil
}

// ParseKey reads a key as MarshalPEM writes it: exactly one PEM "PRIVATE
// KEY" block with no headers and nothing after it but a newline, PKCS #8,
// ECDSA on P-256.
func ParseKey(b []byte) (*Key, error) {
	bad := errors.New("webpush: key: not one PKCS #8 P-256 PEM block")
	if len(b) > MaxKeyFile || !strings.HasPrefix(string(b), "-----BEGIN PRIVATE KEY-----\n") ||
		strings.Count(string(b), "-----BEGIN ") != 1 {
		return nil, bad
	}
	block, rest := pem.Decode(b)
	if block == nil || block.Type != "PRIVATE KEY" || len(block.Headers) != 0 || len(rest) != 0 {
		return nil, bad
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, bad
	}
	priv, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, bad
	}
	// The parser ignores bytes after its ASN.1 objects (outer and inner),
	// so the DER must be exactly what MarshalPEM writes for this key:
	// consumed whole, nothing else carried.
	if der, err := x509.MarshalPKCS8PrivateKey(priv); err != nil || !bytes.Equal(der, block.Bytes) {
		return nil, bad
	}
	return newKey(priv)
}

// MarshalPEM is the key as a PKCS #8 PEM block.
func (k *Key) MarshalPEM() ([]byte, error) {
	if k.parts() == nil {
		return nil, errNoKey
	}
	der, err := x509.MarshalPKCS8PrivateKey(k.parts().priv)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

// PublicKey is the public key as base64url, unpadded: the page's
// applicationServerKey, and the k= of every Authorization header.
// The zero Key's is "".
func (k *Key) PublicKey() string {
	if k.parts() == nil {
		return ""
	}
	return b64(k.parts().pub)
}

// errNoKey: the zero Key, which has nothing to sign or marshal.
var errNoKey = errors.New("webpush: the zero Key")

// Fingerprint is the hex SHA-256 of the public key: what a subscription
// records of the key it was made under (one made under another is dead).
// The zero Key's is "".
func (k *Key) Fingerprint() string {
	if k.parts() == nil {
		return ""
	}
	sum := sha256.Sum256(k.parts().pub)
	return hex.EncodeToString(sum[:])
}

// String, and Format for every verb, value or pointer: a Key prints as
// its fingerprint's start, never a field.
func (k Key) String() string {
	if k.parts() == nil {
		return "webpush.Key{}"
	}
	return "webpush.Key{" + k.Fingerprint()[:16] + "}"
}
func (k Key) GoString() string              { return k.String() }
func (k Key) Format(f fmt.State, verb rune) { io.WriteString(f, k.String()) }

// LoadOrCreateKey is the VAPID key in dir/KeyFile, made on first need.
// dir is made 0700 if missing (peer.PrepareDir), then opened once: an
// os.Root on it, which must be the directory Lstat saw (no final
// symlink), exactly 0700 and ours by that descriptor. Everything after
// is relative to that descriptor, so renaming or replacing the path
// meanwhile changes nothing it does: the lock, the listing, the temp
// file, the link, the removals and the read. The key file must be
// regular, ours, exactly 0600, at most MaxKeyFile, and parse. A new key
// is written to a temp file, fsynced, and linked into place (never
// renamed over), then the directory is fsynced. A key is never replaced:
// every subscription is made under it.
//
// A crash between the temp file's creation and its removal would leave a
// copy of a private key behind, so every load first removes stale temp
// files: names read from the directory and matched by prefix, literally
// (a glob would read the directory's own name as a pattern), each removed
// only if Lstat says it is a regular file of ours. Cleanup and creation
// are one critical section under an flock on KeyLockFile, so one
// process's cleanup can't take another's temp file mid-write, and
// concurrent first runs end with one key.
func LoadOrCreateKey(dir string) (*Key, error) {
	if err := peer.PrepareDir(dir); err != nil {
		return nil, err
	}
	root, err := openDir(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	unlock, err := lockIn(root)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := removeStale(root); err != nil {
		return nil, err
	}
	k, err := loadKeyIn(root)
	if !errors.Is(err, fs.ErrNotExist) {
		return k, err
	}
	nk, err := GenerateKey()
	if err != nil {
		return nil, err
	}
	b, err := nk.MarshalPEM()
	if err != nil {
		return nil, err
	}
	var rnd [12]byte
	rand.Read(rnd[:])
	tmp := tempPrefix + hex.EncodeToString(rnd[:])
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	defer root.Remove(tmp)
	werr := f.Chmod(0o600)
	if werr == nil {
		_, werr = f.Write(b)
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return nil, fmt.Errorf("webpush: %w", werr)
	}
	if err := root.Link(tmp, KeyFile); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	d, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	serr := d.Sync()
	d.Close()
	if serr != nil {
		return nil, fmt.Errorf("webpush: %w", serr)
	}
	return loadKeyIn(root)
}

// openDir opens dir once as an os.Root and holds it to what
// peer.PrepareDir checked by path: the same directory Lstat saw (OpenRoot
// would follow a final symlink; a symlink swapped in shows as another
// file), ours, exactly 0700.
func openDir(dir string) (*os.Root, error) {
	before, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	fi, err := root.Stat(".")
	if err != nil || !os.SameFile(before, fi) || !fi.IsDir() || !owned(fi) ||
		fi.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0o700 {
		root.Close()
		return nil, fmt.Errorf("webpush: %s changed or isn't a 0700 directory of ours", dir)
	}
	return root, nil
}

func owned(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// openIn opens name in root as a regular file of ours, mode exactly
// 0600, never through a symlink: Lstat before (a missing name is
// fs.ErrNotExist, or created when flag has O_CREATE), the open with
// O_NONBLOCK (a FIFO can't hang it), and Lstat after, which must name
// the file the descriptor has. os.Root follows a symlink that stays
// inside the root; the two Lstats refuse one.
func openIn(root *os.Root, name string, flag int) (*os.File, error) {
	refuse := func() error {
		return fmt.Errorf("webpush: %s must be a regular file of ours, mode 0600", filepath.Join(root.Name(), name))
	}
	if fi, err := root.Lstat(name); err == nil && !fi.Mode().IsRegular() {
		return nil, refuse()
	} else if err != nil && (!errors.Is(err, fs.ErrNotExist) || flag&os.O_CREATE == 0) {
		return nil, err
	}
	f, err := root.OpenFile(name, flag|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	after, lerr := root.Lstat(name)
	if err != nil || lerr != nil || !os.SameFile(fi, after) || !fi.Mode().IsRegular() || !owned(fi) ||
		fi.Mode().Perm() != 0o600 {
		f.Close()
		return nil, refuse()
	}
	return f, nil
}

// testLockWait, if set, is called once when lockIn first finds the lock
// held.
var testLockWait func()

// lockIn takes an exclusive flock on KeyLockFile in root (made 0600 if
// missing), waiting up to lockWait.
func lockIn(root *os.Root) (func(), error) {
	f, err := openIn(root, KeyLockFile, os.O_RDWR|os.O_CREATE)
	if err != nil {
		return nil, fmt.Errorf("webpush: lock: %w", err)
	}
	deadline := time.Now().Add(lockWait)
	waited := false
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("webpush: lock: %w", err)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("webpush: %s still held after %v", KeyLockFile, lockWait)
		}
		if !waited && testLockWait != nil {
			testLockWait()
		}
		waited = true
		time.Sleep(20 * time.Millisecond)
	}
}

// removeStale removes the regular files of ours in root whose names start
// with tempPrefix; anything else by that name (a symlink, a directory,
// another's file) stays.
func removeStale(root *os.Root) error {
	d, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("webpush: %w", err)
	}
	names, err := d.Readdirnames(-1)
	d.Close()
	if err != nil {
		return fmt.Errorf("webpush: %w", err)
	}
	for _, name := range names {
		if !strings.HasPrefix(name, tempPrefix) {
			continue
		}
		fi, err := root.Lstat(name)
		if err != nil || !fi.Mode().IsRegular() || !owned(fi) {
			continue
		}
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("webpush: %w", err)
		}
	}
	return nil
}

// loadKeyIn reads and parses KeyFile in root (fs.ErrNotExist if there is
// none).
func loadKeyIn(root *os.Root) (*Key, error) {
	f, err := openIn(root, KeyFile, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxKeyFile+1))
	if err != nil {
		return nil, fmt.Errorf("webpush: %w", err)
	}
	if len(b) > MaxKeyFile {
		return nil, fmt.Errorf("webpush: %s is over %d bytes", filepath.Join(root.Name(), KeyFile), MaxKeyFile)
	}
	k, err := ParseKey(b)
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", err, filepath.Join(root.Name(), KeyFile))
	}
	return k, nil
}

// --- the VAPID token -------------------------------------------------

// jwtHeader is RFC 8292's JOSE header, base64url.
var jwtHeader = b64([]byte(`{"typ":"JWT","alg":"ES256"}`))

// claims are exactly the three RFC 8292 names, in this order.
type claims struct {
	Aud string `json:"aud"`
	Exp int64  `json:"exp"`
	Sub string `json:"sub"`
}

// token is an ES256 JWT for aud (a push service's origin), expiring at
// exp, naming sub: the signature over SHA-256 of header.claims, as JOSE's
// raw R || S, 32 bytes each (RFC 7518 3.4), not ASN.1.
func (k *Key) token(aud string, exp time.Time, sub string) (string, error) {
	if k.parts() == nil {
		return "", errNoKey
	}
	c, err := json.Marshal(claims{Aud: aud, Exp: exp.Unix(), Sub: sub})
	if err != nil {
		return "", err
	}
	input := jwtHeader + "." + b64(c)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, k.parts().priv, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + b64(sig), nil
}

// authorization is the Authorization header for aud at now.
func (k *Key) authorization(aud string, now time.Time, sub string) (string, error) {
	t, err := k.token(aud, now.Add(TokenLife), sub)
	if err != nil {
		return "", err
	}
	return "vapid t=" + t + ", k=" + k.PublicKey(), nil
}

// MaxContact bounds the VAPID contact.
const MaxContact = 256

// validContact: RFC 8292's sub, a mailto: or https: URI. pneu's is the
// project's URL (docs/phone.md, a decision), and comes from config: only
// printable ASCII, exactly as net/url writes it back; an https URL with a
// non-empty host name, no port, no userinfo, no fragment; or mailto: with
// one plain address (net/mail reads it as itself), judged as its escapes
// decode, every escape well formed, no control, space or non-ASCII byte
// once decoded, and no query.
func validContact(s string) bool {
	if s == "" || len(s) > MaxContact {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] >= 0x7f {
			return false
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.String() != s || u.User != nil || u.Fragment != "" {
		return false
	}
	switch u.Scheme {
	case "https":
		return u.Hostname() != "" && u.Port() == "" && u.Opaque == ""
	case "mailto":
		// net/url leaves an opaque part's escapes unchecked, and the
		// mailbox is what they decode to: that is what is judged.
		box, err := url.PathUnescape(u.Opaque)
		if err != nil {
			return false
		}
		for i := 0; i < len(box); i++ {
			if box[i] <= ' ' || box[i] >= 0x7f {
				return false
			}
		}
		a, err := mail.ParseAddress(box)
		return err == nil && a.Name == "" && a.Address == box && u.RawQuery == "" && !u.ForceQuery
	}
	return false
}

// --- Topic -----------------------------------------------------------

const topicInfo = "pneu webpush topic v1"

// TopicLen is a Topic's length: RFC 8030 allows at most 32 characters of
// the base64url alphabet.
const TopicLen = 32

// Topic is the opaque Topic header for a thread: HMAC-SHA-256 of account
// and thread under a key derived from this VAPID key, cut to 24 bytes, so
// 32 base64url characters. The push service sees that two messages share
// a thread and nothing else; a newer one replaces an undelivered older
// one. A new VAPID key makes new topics, as it makes every subscription
// dead.
func (k *Key) Topic(account, thread string) string {
	if k.parts() == nil {
		return ""
	}
	m := hmac.New(sha256.New, k.parts().topicK)
	var n [binary.MaxVarintLen64]byte
	for _, s := range []string{account, thread} {
		m.Write(n[:binary.PutUvarint(n[:], uint64(len(s)))])
		m.Write([]byte(s))
	}
	return b64(m.Sum(nil)[:24])
}
