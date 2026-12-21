// Package phone is the phone listener (docs/phone.md): this node's
// tailnet addresses on the phone port, HTTPS with the node's ts.net
// certificate, open only to paired phones' nodes, and their pairing.
//
// phones.json is its one file of state, in $XDG_STATE_HOME/pneu/phone,
// written only by `pneu phone` under phones.lock: read, modify,
// generation+1, temp + fsync + rename + fsync dir. The daemon only reads
// it, on a phones-reload naming its generation and the SHA-256 of its
// bytes. Everything is checked on every open: the directory exactly 0700
// and ours (Lstat, no symlink), each file regular, ours, 0600, opened
// O_NOFOLLOW, size-capped, and parsed strictly (each key once, nothing
// after, every field bounded). The daemon's own file beside it, pairing,
// counts wrong tries (pairing.go).
package phone

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/jsonopt"
	"github.com/jmckible/pneu/internal/peer"
	"github.com/jmckible/pneu/internal/tailscale"
)

// File names in the phone directory. The lock file is never replaced or
// removed: a lock on a file a rename retires would be on an inode the next
// writer doesn't open (N8).
const (
	PhonesFile     = "phones.json"
	PairingFile    = "pairing"
	LockFile       = "phones.lock"
	DaemonLockFile = "daemon.lock"
)

// Bounds.
const (
	Version   = 1
	MaxFile   = 32 << 10
	MaxPhones = 16
	maxGen    = 1 << 53
)

// CodeTTL is how long a pairing code may be entered; AttemptTTL how long
// after a right code the number may be confirmed and Continue pressed.
const (
	CodeTTL    = 10 * time.Minute
	AttemptTTL = 10 * time.Minute
)

// Dir is the phone directory under the state dir ($XDG_STATE_HOME/pneu).
func Dir(stateDir string) string { return filepath.Join(stateDir, "phone") }

// State is a record's state.
type State string

const (
	// Pairing: a code is out; the node may see the pairing pages.
	Pairing State = "pairing"
	// Paired: the record holds its session's hash.
	Paired State = "paired"
)

// Consent is the yes `pneu phone init` recorded: the certificate name it
// showed, and when. The daemon asks for a certificate only for it.
type Consent struct {
	Domain string
	At     time.Time
}

// Record is one phone.
type Record struct {
	Name  string
	Node  string // its Tailscale StableID
	State State
	// Code is the pairing code's hash (CodeHash) and Expires its end;
	// pairing only.
	Code    string
	Expires time.Time
	// Session is the SHA-256 (hex) of the cookie's token; paired only.
	Session string
	Added   time.Time
}

// File is phones.json's content.
type File struct {
	Generation uint64 // 0 only before the first commit
	Consent    *Consent
	Phones     []Record
}

// Snapshot is one generation as read: the file and the hash of its bytes.
type Snapshot struct {
	File
	Hash string
}

// Lookup is the record named name, or nil.
func (f *File) Lookup(name string) *Record {
	for i := range f.Phones {
		if f.Phones[i].Name == name {
			return &f.Phones[i]
		}
	}
	return nil
}

// ByNode is the record for node, or nil.
func (f *File) ByNode(node string) *Record {
	for i := range f.Phones {
		if f.Phones[i].Node == node {
			return &f.Phones[i]
		}
	}
	return nil
}

func sameRecord(a, b Record) bool {
	return a.Name == b.Name && a.Node == b.Node && a.State == b.State && a.Code == b.Code &&
		a.Expires.Equal(b.Expires) && a.Session == b.Session && a.Added.Equal(b.Added)
}

// ErrNoPhones: there is no phones.json (pneu phone init was never run),
// or no phone directory. It wraps fs.ErrNotExist.
var ErrNoPhones = fmt.Errorf("phone: no phones.json (pneu phone init sets it up): %w", fs.ErrNotExist)

// Store is the phone directory.
type Store struct{ Dir string }

func (s Store) path(name string) string { return filepath.Join(s.Dir, name) }

// Load reads the current generation without a lock (the daemon's read).
// ErrNoPhones when there's none.
func (s Store) Load() (Snapshot, error) {
	if err := checkDir(s.Dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Snapshot{}, ErrNoPhones
		}
		return Snapshot{}, err
	}
	b, err := readPrivate(s.path(PhonesFile), MaxFile)
	if errors.Is(err, fs.ErrNotExist) {
		return Snapshot{}, ErrNoPhones
	}
	if err != nil {
		return Snapshot{}, err
	}
	f, err := Parse(b)
	if err != nil {
		return Snapshot{}, fmt.Errorf("phone: %s: %w", s.path(PhonesFile), err)
	}
	return Snapshot{File: f, Hash: Hash(b)}, nil
}

// Hash is the hex SHA-256 of a file's bytes: what phones-reload names.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SHA is the hex SHA-256 of s.
func SHA(s string) string { return Hash([]byte(s)) }

// --- codes and tokens --------------------------------------------------

// codeAlphabet is the code's: no 0, 1, I or O to misread.
const codeAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"

// CodeLen is a code's length, printed as two groups of four.
const CodeLen = 8

// NormalizeCode is a typed code as compared: upper case, spaces and
// hyphens dropped; ok false unless that is CodeLen letters of the
// alphabet.
func NormalizeCode(typed string) (string, bool) {
	if len(typed) > 64 {
		return "", false
	}
	var b strings.Builder
	for _, r := range strings.ToUpper(typed) {
		switch {
		case r == ' ' || r == '-':
		case r < 128 && strings.ContainsRune(codeAlphabet, r):
			b.WriteRune(r)
		default:
			return "", false
		}
	}
	if b.Len() != CodeLen {
		return "", false
	}
	return b.String(), true
}

// CodeHash is what the record keeps of a code, bound to the phone it was
// made for.
func CodeHash(name, node, code string) string {
	return SHA("pneu-phone-code\x00" + name + "\x00" + node + "\x00" + code)
}

// NewCode is a fresh code (40 bits from crypto/rand), and how it is shown.
func NewCode() (code, shown string) {
	b := make([]byte, CodeLen)
	randRead(b)
	out := make([]byte, CodeLen)
	for i, c := range b {
		out[i] = codeAlphabet[int(c)%len(codeAlphabet)] // 256 is a multiple of 32: no bias
	}
	return string(out), string(out[:4]) + "-" + string(out[4:])
}

// equalHex compares two hashes in constant time.
func equalHex(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// --- the file's shape --------------------------------------------------

func formatTime(t time.Time) string { return t.UTC().Truncate(time.Second).Format(time.RFC3339) }

// parseTime reads a time written by formatTime, and only that spelling,
// from 2020 on.
func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || formatTime(t) != s || t.Year() < 2020 {
		return time.Time{}, errors.New("not a UTC RFC 3339 time")
	}
	return t, nil
}

func validTime(t time.Time) bool {
	_, err := parseTime(formatTime(t))
	return err == nil && t.Equal(t.Truncate(time.Second))
}

var hexRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidHash: 64 lowercase hex digits.
func ValidHash(h string) bool { return hexRE.MatchString(h) }

// Validate checks every field against its rule, and that no two records
// share a name or a node.
func (f File) Validate() error {
	if f.Consent != nil && (!tailscale.ValidCertDomain(f.Consent.Domain) || !validTime(f.Consent.At)) {
		return errors.New("bad consent")
	}
	if len(f.Phones) > MaxPhones {
		return fmt.Errorf("more than %d phones", MaxPhones)
	}
	for i, r := range f.Phones {
		if err := r.validate(); err != nil {
			return err
		}
		for _, o := range f.Phones[:i] {
			if o.Name == r.Name {
				return fmt.Errorf("two phones named %s", r.Name)
			}
			if o.Node == r.Node {
				return fmt.Errorf("phones %s and %s are one node", o.Name, r.Name)
			}
		}
	}
	return nil
}

func (r Record) validate() error {
	switch {
	case !control.ValidPhoneName(r.Name):
		return errors.New("bad phone name")
	case !peer.ValidNode(r.Node):
		return fmt.Errorf("phone %s: bad node", r.Name)
	case !validTime(r.Added):
		return fmt.Errorf("phone %s: bad added time", r.Name)
	}
	switch r.State {
	case Pairing:
		if !ValidHash(r.Code) || !validTime(r.Expires) || r.Session != "" {
			return fmt.Errorf("phone %s: bad pairing record", r.Name)
		}
	case Paired:
		if !ValidHash(r.Session) || r.Code != "" || !r.Expires.IsZero() {
			return fmt.Errorf("phone %s: bad paired record", r.Name)
		}
	default:
		return fmt.Errorf("phone %s: bad state", r.Name)
	}
	return nil
}

// Parse reads phones.json's bytes: exactly the known keys, each once, no
// null, nothing after, every field bounded and valid. consent is the one
// optional key.
func Parse(b []byte) (File, error) {
	type recordIn struct {
		Name    *string `json:"name"`
		Node    *string `json:"node"`
		State   *string `json:"state"`
		Code    *string `json:"code"`
		Expires *string `json:"expires"`
		Session *string `json:"session"`
		Added   *string `json:"added"`
	}
	var w struct {
		Version    *uint64 `json:"version"`
		Generation *uint64 `json:"generation"`
		Consent    *struct {
			Domain *string `json:"domain"`
			At     *string `json:"at"`
		} `json:"consent"`
		Phones jsontext.Value `json:"phones"`
	}
	if err := decode(b, &w); err != nil {
		return File{}, err
	}
	if !present(w.Version, w.Generation, w.Phones) {
		return File{}, errors.New("a field missing")
	}
	if *w.Version > 1000 || *w.Generation > maxGen {
		return File{}, errors.New("a field over its bound")
	}
	phones, err := list[recordIn](w.Phones, MaxPhones)
	if err != nil {
		return File{}, err
	}
	f := File{Generation: *w.Generation, Phones: []Record{}}
	if c := w.Consent; c != nil {
		if err := fields(256, c.Domain, c.At); err != nil {
			return File{}, fmt.Errorf("consent: %w", err)
		}
		at, err := parseTime(*c.At)
		if err != nil {
			return File{}, fmt.Errorf("consent: %w", err)
		}
		f.Consent = &Consent{*c.Domain, at}
	}
	for _, p := range phones {
		if err := fields(128, p.Name, p.Node, p.State, p.Code, p.Expires, p.Session, p.Added); err != nil {
			return File{}, err
		}
		r := Record{Name: *p.Name, Node: *p.Node, State: State(*p.State), Code: *p.Code, Session: *p.Session}
		var err error
		if *p.Expires != "" {
			if r.Expires, err = parseTime(*p.Expires); err != nil {
				return File{}, err
			}
		}
		if r.Added, err = parseTime(*p.Added); err != nil {
			return File{}, err
		}
		f.Phones = append(f.Phones, r)
	}
	if *w.Version != Version {
		return File{}, errors.New("another version")
	}
	if f.Generation == 0 {
		return File{}, errors.New("generation 0")
	}
	if err := f.Validate(); err != nil {
		return File{}, err
	}
	return f, nil
}

// errNotOurs is every refusal of a phone file's decode, in fixed words:
// the decoder's own can quote the file, and subs.json holds endpoints
// and keys.
var errNotOurs = errors.New("not JSON as pneu writes it")

// decode reads one of the phone directory's files into v: exactly the
// keys v names, each once at every depth, no null, nothing after.
func decode(b []byte, v any) error {
	if jsonv2.Unmarshal(b, v, jsonopt.Strict) != nil {
		return errNotOurs
	}
	return nil
}

// list reads raw, a list the decode left as written, an element at a
// time, and stops past max: a count cap holds before the work of
// decoding the rest. Its errors are fixed words.
func list[T any](raw jsontext.Value, max int) ([]T, error) {
	out, err := jsonopt.Array[T](raw, max, jsonopt.Strict)
	if errors.Is(err, jsonopt.ErrOver) {
		return nil, fmt.Errorf("more than %d entries", max)
	}
	if err != nil {
		return nil, errNotOurs
	}
	return out, nil
}

// present reports whether each of ps, a pointer, slice or map a decode
// leaves nil for a key that isn't there, was set.
func present(ps ...any) bool {
	return !slices.ContainsFunc(ps, func(p any) bool { return reflect.ValueOf(p).IsNil() })
}

// fields checks an object's required strings: all present, each at most
// max bytes.
func fields(max int, ss ...*string) error {
	for _, s := range ss {
		if s == nil {
			return errors.New("a field missing")
		}
		if len(*s) > max {
			return fmt.Errorf("a field over %d bytes", max)
		}
	}
	return nil
}

// atMost checks an object's required numbers: all present, each at most
// max.
func atMost(max uint64, ns ...*uint64) error {
	for _, n := range ns {
		if n == nil {
			return errors.New("a field missing")
		}
		if *n > max {
			return fmt.Errorf("a field over %d", max)
		}
	}
	return nil
}

type wireRecord struct {
	Name    string `json:"name"`
	Node    string `json:"node"`
	State   string `json:"state"`
	Code    string `json:"code"`
	Expires string `json:"expires"`
	Session string `json:"session"`
	Added   string `json:"added"`
}

type wireConsent struct {
	Domain string `json:"domain"`
	At     string `json:"at"`
}

type wire struct {
	Version    int          `json:"version"`
	Generation uint64       `json:"generation"`
	Consent    *wireConsent `json:"consent,omitempty"`
	Phones     []wireRecord `json:"phones"`
}

// encode is f's bytes, deterministic.
func encode(f File) ([]byte, error) {
	w := wire{Version: Version, Generation: f.Generation, Phones: []wireRecord{}}
	if f.Consent != nil {
		w.Consent = &wireConsent{f.Consent.Domain, formatTime(f.Consent.At)}
	}
	for _, r := range f.Phones {
		wr := wireRecord{Name: r.Name, Node: r.Node, State: string(r.State), Code: r.Code, Session: r.Session, Added: formatTime(r.Added)}
		if !r.Expires.IsZero() {
			wr.Expires = formatTime(r.Expires)
		}
		w.Phones = append(w.Phones, wr)
	}
	b, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func (f File) clone() File {
	f.Phones = slices.Clone(f.Phones)
	if f.Phones == nil {
		f.Phones = []Record{}
	}
	if f.Consent != nil {
		c := *f.Consent
		f.Consent = &c
	}
	return f
}

// --- writing, under phones.lock ----------------------------------------

// Locked is the store under phones.lock: the only way to write phones.json.
type Locked struct {
	s Store
	f *os.File
}

// LockWait bounds how long a command waits for phones.lock.
const LockWait = 10 * time.Second

// Lock takes phones.lock (exclusive flock), creating the phone directory
// (0700) and the lock file (0600) if needed, waiting until ctx ends.
func (s Store) Lock(ctx context.Context) (*Locked, error) {
	if err := prepareDir(s.Dir); err != nil {
		return nil, err
	}
	f, err := openLock(s.path(LockFile))
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &Locked{s: s, f: f}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("phone: lock: %w", err)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("phone: %s is held by another pneu phone: %w", s.path(LockFile), ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Unlock releases phones.lock.
func (l *Locked) Unlock() {
	syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	l.f.Close()
}

// Current is the generation on disk, read under the lock; a zero
// Snapshot when there's none.
func (l *Locked) Current() (Snapshot, error) {
	cur, err := l.s.Load()
	if errors.Is(err, ErrNoPhones) {
		return Snapshot{File: File{Phones: []Record{}}}, nil
	}
	return cur, err
}

// Update is the one write: it reads the current generation, lets modify
// change a copy, checks the result, and writes it as the next generation.
// modify returning an error writes nothing.
func (l *Locked) Update(modify func(f *File) error) (Snapshot, error) {
	cur, err := l.Current()
	if err != nil {
		return Snapshot{}, err
	}
	next := cur.File.clone()
	if err := modify(&next); err != nil {
		return Snapshot{}, err
	}
	next.Generation = cur.Generation + 1
	if next.Generation >= maxGen {
		return Snapshot{}, errors.New("phone: generation exhausted")
	}
	if err := next.Validate(); err != nil {
		return Snapshot{}, fmt.Errorf("phone: %w", err)
	}
	b, err := encode(next)
	if err != nil {
		return Snapshot{}, err
	}
	if len(b) > MaxFile {
		return Snapshot{}, fmt.Errorf("phone: phones.json over %d bytes", MaxFile)
	}
	if err := writeAtomic(l.s.path(PhonesFile), b); err != nil {
		return Snapshot{}, fmt.Errorf("phone: %w", err)
	}
	return Snapshot{File: next.clone(), Hash: Hash(b)}, nil
}

// --- the daemon's lock ---------------------------------------------------

// ErrDaemonRunning: another process holds daemon.lock, so a phone
// listener runs (or is still closing).
var ErrDaemonRunning = errors.New("phone: the daemon's lock is held")

// DaemonLock is daemon.lock, held by a phone listener from its start until
// it has closed every connection (review Q1). The commands decide "no
// daemon" only by taking it, never from a missing control socket: the
// socket closes before the listener does.
type DaemonLock struct{ f *os.File }

// TryDaemonLock takes daemon.lock without waiting; ErrDaemonRunning when
// it's held.
func (s Store) TryDaemonLock() (*DaemonLock, error) {
	if err := prepareDir(s.Dir); err != nil {
		return nil, err
	}
	f, err := openLock(s.path(DaemonLockFile))
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrDaemonRunning
		}
		return nil, fmt.Errorf("phone: daemon lock: %w", err)
	}
	return &DaemonLock{f: f}, nil
}

// LockDaemon takes daemon.lock, waiting until ctx ends (a command's probe
// holds it only for a moment).
func (s Store) LockDaemon(ctx context.Context) (*DaemonLock, error) {
	for {
		l, err := s.TryDaemonLock()
		if !errors.Is(err, ErrDaemonRunning) {
			return l, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("phone: %s is held by another pneu: %w", s.path(DaemonLockFile), ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Unlock releases daemon.lock.
func (d *DaemonLock) Unlock() {
	syscall.Flock(int(d.f.Fd()), syscall.LOCK_UN)
	d.f.Close()
}

// DaemonRunning probes daemon.lock without keeping it: true when someone
// holds it. An error is neither answer.
func (s Store) DaemonRunning() (bool, error) {
	d, err := s.TryDaemonLock()
	if errors.Is(err, ErrDaemonRunning) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	d.Unlock()
	return false, nil
}

// --- files -------------------------------------------------------------

// prepareDir makes the phone directory (and its parent) 0700 if missing,
// then checks it.
func prepareDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("phone: %w", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("phone: %w", err)
	}
	return checkDir(dir)
}

// checkDir insists, via Lstat so a symlink is seen as one: a directory,
// ours, mode exactly 0700.
func checkDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return fmt.Errorf("phone: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("phone: %s is not a directory (%v); remove it", dir, fi.Mode().Type())
	}
	if uid, ok := ownerOf(fi); !ok || uid != os.Getuid() {
		return fmt.Errorf("phone: %s is owned by uid %d, not us", dir, uid)
	}
	if m := fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky); m != 0o700 {
		return fmt.Errorf("phone: %s has mode %v, want exactly 0700; chmod 700 it", dir, m)
	}
	return nil
}

func ownerOf(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, false
	}
	return int(st.Uid), true
}

// checkPrivate insists an open file is a regular file of ours, mode
// exactly 0600.
func checkPrivate(f *os.File, name string) error {
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("phone: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("phone: %s isn't a regular file", name)
	}
	if uid, ok := ownerOf(fi); !ok || uid != os.Getuid() {
		return fmt.Errorf("phone: %s is owned by uid %d, not us", name, uid)
	}
	if m := fi.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky); m != 0o600 {
		return fmt.Errorf("phone: %s has mode %v, want 0600", name, m)
	}
	return nil
}

// readPrivate reads path (O_NOFOLLOW, and O_NONBLOCK so a FIFO planted
// there can't hang the open), checked by checkPrivate, at most max bytes.
func readPrivate(path string, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("phone: %s is a symlink", path)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("phone: %w", err)
	}
	defer f.Close()
	if err := checkPrivate(f, path); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, fmt.Errorf("phone: %w", err)
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("phone: %s is over %d bytes", path, max)
	}
	return b, nil
}

// openLock opens (creating 0600) a lock file, checked by checkPrivate.
func openLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("phone: %s is a symlink", path)
		}
		return nil, fmt.Errorf("phone: lock: %w", err)
	}
	if err := checkPrivate(f, path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// writeAtomic replaces path with b, 0600: temp file, fsync, rename, fsync
// the directory, so a crash leaves the old generation or the new one.
func writeAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := checkDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
