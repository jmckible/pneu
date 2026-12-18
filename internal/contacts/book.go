package contacts

// The Book is the daemon's contacts (docs/contacts.md C3, C4, C9): a
// worker per account contacts.json has on, each account's index in
// memory, the cache on disk, and each account's health. The holder hands
// it every generation it applies (Apply); the web server reads it.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/push/state"
)

// The sync's timings and bounds (C3, C4).
const (
	// Every is how often a pass runs.
	Every = 6 * time.Hour
	// MaxJitter bounds the delay before a worker's first pass.
	MaxJitter = time.Minute
	// recheck caps every wait, so a wall-clock jump (a suspend) is seen
	// within it.
	recheck = 5 * time.Minute
	// retryLo is the first wait after a pass that failed for a reason
	// that may pass by itself; it doubles to Every.
	retryLo = 5 * time.Minute

	// PhotoFetches is how many photos download at once.
	PhotoFetches = 4
	// MaxPhotos is how many photos a pass fetches; the rest wait.
	MaxPhotos = 500
	// PhotoAge: a photo fetched longer ago than this is fetched again.
	PhotoAge = 30 * 24 * time.Hour
	// MaxCache caps an account's photo files; past it new photos wait.
	MaxCache = 64 << 20
)

// JoinWait bounds how long Apply waits for cancelled workers: their
// requests end on cancellation, so this is slack inside
// control.ReloadTimeout. A var so tests can shorten it.
var JoinWait = 2 * time.Second

// Clock is the book's time, a wall clock: push.Clock's shape, and
// googletest.Clock's.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time                         { return time.Now().Round(0) }
func (wallClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// BookOptions configure a Book.
type BookOptions struct {
	API *google.API
	// Credentials are the push client's, read when a generation has
	// accounts on (main: client.json).
	Credentials func() (google.Credentials, error)
	// CacheRoot is CacheRoot(); "" refuses any generation with an
	// account on.
	CacheRoot string
	// Clock defaults to the wall clock.
	Clock Clock
	// Jitter is the delay before a worker's first pass; default uniform
	// in [0, MaxJitter).
	Jitter func() time.Duration
	// Logf defaults to log.Printf. Lines name an account, an op and a
	// code, never a name, address, URL or token.
	Logf func(format string, args ...any)
}

// Book runs contacts. Its methods are safe for concurrent use, and its
// read methods (Lookup, Saved, Named, OpenPhoto, Health) are nil-safe:
// a nil *Book has no contacts.
type Book struct {
	o     BookOptions
	clock Clock
	logf  func(string, ...any)

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.RWMutex
	stopped  bool
	accounts map[string]*account
	draining []*worker // cancelled, not yet joined

	// Tests only: the cache cap, the photo fetch, and hooks around a pass.
	maxCache   int64
	fetch      func(ctx context.Context, url string) ([]byte, error)
	beforePass func(account string)
	afterPass  func(account string)
}

// account is one on account's state.
type account struct {
	index  *Index // nil until loaded or a pass commits one
	worker *worker
	health string // one of control.ContactsStates
}

// NewBook makes a book; the holder's Apply starts its workers.
func NewBook(o BookOptions) *Book {
	b := &Book{o: o, clock: o.Clock, logf: o.Logf, accounts: map[string]*account{}, maxCache: MaxCache}
	if b.clock == nil {
		b.clock = wallClock{}
	}
	if b.logf == nil {
		b.logf = log.Printf
	}
	if b.o.Jitter == nil {
		b.o.Jitter = func() time.Duration { return rand.N(MaxJitter) }
	}
	b.fetch = func(ctx context.Context, url string) ([]byte, error) { return b.o.API.Photo(ctx, url) }
	b.ctx, b.cancel = context.WithCancel(context.Background())
	return b
}

// workerKey is what a worker runs on: a change to any of it is a new
// worker.
func workerKey(c state.Contact, creds google.Credentials) string {
	return strings.Join([]string{c.Address, c.Sub, c.Refresh, creds.ID, creds.Secret}, "\x00")
}

// Apply makes snap the running generation (the holder's Options.Apply):
// workers for accounts no longer on, or whose address, sub, refresh token
// or client changed, are cancelled and joined before it returns; the
// cache of every account not on is deleted and its index dropped; an
// account newly running gets its index from disk if that records its
// address and sub (else its cache is deleted), and a worker. No network.
func (b *Book) Apply(snap state.ContactsSnapshot) error {
	var creds google.Credentials
	if len(snap.Accounts) > 0 {
		if b.o.CacheRoot == "" {
			return errors.New("contacts: no cache directory")
		}
		var err error
		if creds, err = b.o.Credentials(); err != nil {
			return err
		}
		if creds.ID != snap.Client {
			return errors.New("contacts: contacts.json names another client than client.json's")
		}
	}

	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return errors.New("contacts: stopping")
	}
	for name, a := range b.accounts {
		c, on := snap.Accounts[name]
		if a.worker != nil && (!on || a.worker.key != workerKey(c, creds)) {
			a.worker.cancel()
			b.draining = append(b.draining, a.worker)
			a.worker = nil
		}
		if !on {
			delete(b.accounts, name)
		}
	}
	b.mu.Unlock()
	if err := b.join(); err != nil {
		return err
	}

	if b.o.CacheRoot != "" {
		keep := map[string]bool{}
		for name := range snap.Accounts {
			keep[name] = true
		}
		if err := sweepRoot(b.o.CacheRoot, keep); err != nil {
			b.logf("contacts: the cache of an account that's off couldn't be deleted: %v", err)
		}
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return errors.New("contacts: stopping")
	}
	for _, name := range slices.Sorted(maps.Keys(snap.Accounts)) {
		c := snap.Accounts[name]
		a := b.accounts[name]
		if a == nil {
			a = &account{}
			b.accounts[name] = a
		}
		if a.worker != nil {
			continue
		}
		if a.index == nil || a.index.Address != c.Address || a.index.Sub != c.Sub {
			a.index = b.loadIndex(name, c)
		}
		a.health = control.ContactsStarting
		a.worker = b.newWorker(name, c, creds)
		a.worker.start()
	}
	return nil
}

// loadIndex is account's index on disk if it records c's address and sub.
// Anything else (none, unreadable, another grant's) deletes the account's
// cache, and the first pass rebuilds it.
func (b *Book) loadIndex(name string, c state.Contact) *Index {
	dir := filepath.Join(b.o.CacheRoot, name)
	err := checkDir(b.o.CacheRoot)
	if err == nil {
		err = checkDir(dir)
	}
	var raw []byte
	if err == nil {
		raw, err = readPrivate(filepath.Join(dir, indexFile), MaxIndex)
	}
	if err == nil {
		idx, err := parseIndex(raw)
		if err == nil && idx.Address == c.Address && idx.Sub == c.Sub {
			return idx
		}
	}
	if err := removeAccount(b.o.CacheRoot, name); err != nil {
		b.logf("contacts %s: the cache couldn't be deleted: %v", name, err)
	}
	return nil
}

// join waits up to JoinWait for every cancelled worker to finish.
func (b *Book) join() error {
	b.mu.Lock()
	ws := slices.Clone(b.draining)
	b.mu.Unlock()
	if len(ws) == 0 {
		return nil
	}
	all := make(chan struct{})
	go func() {
		for _, w := range ws {
			<-w.done
		}
		close(all)
	}()
	select {
	case <-all:
	case <-time.After(JoinWait):
		return fmt.Errorf("contacts: a stopped worker is still finishing after %v", JoinWait)
	}
	b.mu.Lock()
	b.draining = slices.DeleteFunc(b.draining, func(w *worker) bool { return slices.Contains(ws, w) })
	b.mu.Unlock()
	return nil
}

// Stop cancels every worker and waits for them. Apply refuses after it.
func (b *Book) Stop() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.stopped = true
	b.cancel()
	ws := slices.Clone(b.draining)
	for _, a := range b.accounts {
		if a.worker != nil {
			ws = append(ws, a.worker)
		}
	}
	b.mu.Unlock()
	for _, w := range ws {
		<-w.done
	}
}

// current is w's account if w is still its worker, under b.mu.
func (b *Book) current(w *worker) *account {
	a := b.accounts[w.name]
	if a == nil || a.worker != w || w.ctx.Err() != nil {
		return nil
	}
	return a
}

// publish makes idx w's account's index, if w is still its worker.
func (b *Book) publish(w *worker, idx *Index) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.current(w)
	if a == nil {
		return false
	}
	a.index = idx
	return true
}

// setHealth records w's account's health, if w is still its worker.
func (b *Book) setHealth(w *worker, h string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if a := b.current(w); a != nil {
		a.health = h
	}
}

// indexOf is w's account's index (nil for none).
func (b *Book) indexOf(w *worker) *Index {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if a := b.accounts[w.name]; a != nil {
		return a.index
	}
	return nil
}

// --- reading ---------------------------------------------------------------

// Health is the account's contacts health (C9): off when it isn't on,
// starting until a pass has finished, then what the last pass found.
func (b *Book) Health(account string) string {
	if b == nil {
		return control.ContactsOff
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if a := b.accounts[account]; a != nil {
		return a.health
	}
	return control.ContactsOff
}

// Person is what an account's index says of an address.
type Person struct {
	Name  string // "" for none
	Saved bool
	// Photo is the photo's hash (its /avatar name), "" when there's none
	// or its file isn't in the cache.
	Photo string
}

// Lookup is what account's index says of address (compared lowercased);
// false when it names no such address.
func (b *Book) Lookup(account, address string) (Person, bool) {
	idx := b.index(account)
	if idx == nil {
		return Person{}, false
	}
	e, ok := idx.Entries[strings.ToLower(address)]
	if !ok {
		return Person{}, false
	}
	p := Person{Name: e.Name, Saved: e.Saved}
	if r, ok := idx.Photos[e.Photo]; ok && e.Photo != "" && r.File != "" &&
		isPhoto(filepath.Join(b.o.CacheRoot, account, photosDir), r.File) {
		p.Photo = r.File
	}
	return p, true
}

// SavedContact is one of an account's saved contacts.
type SavedContact struct {
	Name    string // "" for none
	Address string // lowercased, one mailbox
}

// Saved is account's saved contacts, by address.
func (b *Book) Saved(account string) []SavedContact {
	idx := b.index(account)
	if idx == nil {
		return nil
	}
	var out []SavedContact
	for a, e := range idx.Entries {
		if e.Saved {
			out = append(out, SavedContact{Name: e.Name, Address: a})
		}
	}
	slices.SortFunc(out, func(x, y SavedContact) int { return strings.Compare(x.Address, y.Address) })
	return out
}

// Named reports whether hash is a photo account's current index names.
func (b *Book) Named(account, hash string) bool {
	idx := b.index(account)
	return idx != nil && ValidHash(hash) && idx.files[hash]
}

// ErrNoPhoto: the account's index names no such photo, or its file isn't
// in the cache.
var ErrNoPhoto = errors.New("contacts: no such photo")

// OpenPhoto opens the photo hash if account's current index names it:
// a regular file of ours, never through a symlink. The caller closes it.
func (b *Book) OpenPhoto(account, hash string) (*os.File, error) {
	if !b.Named(account, hash) {
		return nil, ErrNoPhoto
	}
	f, err := openPrivate(filepath.Join(b.o.CacheRoot, account, photosDir, hash+".jpg"))
	if err != nil {
		return nil, ErrNoPhoto
	}
	return f, nil
}

func (b *Book) index(account string) *Index {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if a := b.accounts[account]; a != nil {
		return a.index
	}
	return nil
}
