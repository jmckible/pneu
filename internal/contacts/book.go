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

// JoinWait bounds how long Apply waits for cancelled workers: everything
// a worker blocks on ends on cancellation, so this is slack inside
// control.ReloadTimeout.
const JoinWait = 2 * time.Second

// ErrPending: Apply couldn't finish what the generation asks: a cancelled
// worker was still finishing when JoinWait ran out, or a cache couldn't
// be deleted. The generation runs as far as it could; the next Apply (a
// reload, or the next start) finishes the rest.
var ErrPending = errors.New("contacts: not done stopping an account's worker or deleting its cache; the next reload or start finishes it")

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
	// OnIndex, if set, is called with an account's name after the index
	// in memory for it changes: loaded from disk by Apply, or a pass's
	// commit published. Never under the book's lock; it must not block
	// (the web server's senders' backfill, docs/contacts.md C7, only
	// queues).
	OnIndex func(account string)
	// OnChange is told the account whose health a pass changed, with no
	// lock held (the server's account view reads Health). A change Apply
	// makes is the holder's to tell (Options.OnChange). nil: nobody.
	OnChange func(account string)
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
	// slots holds a place per photo download running, PhotoFetches across
	// every account.
	slots chan struct{}

	mu       sync.RWMutex
	stopped  bool
	accounts map[string]*account
	draining []*worker // cancelled, not yet joined
	// named: a generation given to a book with no CacheRoot named an
	// account, so a cache it can't see may be on disk.
	named bool

	// Tests only: JoinWait, the cache cap, the photo fetch, hooks around a
	// pass, one before a photo waits for its place, and one between
	// index.json's rename and its publication.
	joinWait   time.Duration
	maxCache   int64
	placing    func()
	fetch      func(ctx context.Context, url string) ([]byte, error)
	beforePass func(account string)
	afterPass  func(account string)
	renamed    func(w *worker)
}

// account is one on account's state.
type account struct {
	index        *Index // nil until loaded or a pass commits one
	worker       *worker
	health       string // one of control.ContactsStates
	address, sub string // the grant it's on for: only an index of it is taken
}

// NewBook makes a book; the holder's Apply starts its workers.
func NewBook(o BookOptions) *Book {
	b := &Book{o: o, clock: o.Clock, logf: o.Logf, accounts: map[string]*account{}, joinWait: JoinWait, maxCache: MaxCache,
		slots: make(chan struct{}, PhotoFetches)}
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

// Apply makes snap the running generation (the holder's Options.Apply),
// with creds the push client's (client.json, held to snap by the holder):
// workers for accounts no longer on, or whose address, sub, refresh token
// or client changed, are cancelled and joined; the cache of every account
// not on is deleted and its index dropped; an account newly running gets
// its index from disk if that records its address and sub (else its
// cache is deleted), and a worker, once any worker it had is joined. No
// network. Anything of that not done within JoinWait, or a deletion that
// fails or can't be confirmed, is ErrPending: the next Apply tries it
// again. With no CacheRoot, a generation with an account on is refused,
// and one with none is pending once any generation has named one: a
// cache this book can't see may be there.
func (b *Book) Apply(snap state.ContactsSnapshot, creds google.Credentials) error {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return errStopping
	}
	if b.o.CacheRoot == "" {
		b.named = b.named || len(snap.Accounts) > 0
		named := b.named
		b.mu.Unlock()
		switch {
		case len(snap.Accounts) > 0:
			return errors.New("contacts: no cache directory")
		case named:
			return fmt.Errorf("%w (no cache directory to delete an account's cache from)", ErrPending)
		}
		return nil
	}
	for name, a := range b.accounts {
		c, on := snap.Accounts[name]
		if a.worker != nil && (!on || a.worker.key != workerKey(c, creds)) {
			a.worker.cancel()
			b.draining = append(b.draining, a.worker)
			a.worker = nil
			a.health = control.ContactsStarting
		}
		switch {
		case !on:
			delete(b.accounts, name)
			continue
		case a.index != nil && (a.index.Address != c.Address || a.index.Sub != c.Sub):
			a.index = nil // another grant's: never served
		}
		a.address, a.sub = c.Address, c.Sub
	}
	b.mu.Unlock()

	busy := b.join(b.joinWait)
	var pending []string
	if len(busy) > 0 {
		pending = append(pending, fmt.Sprintf("%d stopped worker(s) still finishing", len(busy)))
	}
	// A worker still finishing may yet write its account's cache: that
	// one is deleted once it's joined.
	keep := maps.Clone(busy)
	for name := range snap.Accounts {
		keep[name] = true
	}
	if err := sweepRoot(b.o.CacheRoot, keep); err != nil {
		pending = append(pending, err.Error())
	}

	var loaded []string
	defer func() { b.indexed(loaded) }() // after the unlock below
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.stopped {
		return errStopping
	}
	for _, name := range slices.Sorted(maps.Keys(snap.Accounts)) {
		c := snap.Accounts[name]
		a := b.accounts[name]
		if a == nil {
			a = &account{health: control.ContactsStarting, address: c.Address, sub: c.Sub}
			b.accounts[name] = a
		}
		if a.worker != nil || busy[name] {
			continue
		}
		if a.index == nil {
			idx, err := b.loadIndex(name, c)
			if err != nil {
				a.health = control.ContactsFailing
				pending = append(pending, name+": "+err.Error())
				continue
			}
			a.index = idx
			if idx != nil {
				loaded = append(loaded, name)
			}
		}
		a.health = control.ContactsStarting
		a.worker = b.newWorker(name, c, creds)
		a.worker.start()
	}
	if len(pending) > 0 {
		return fmt.Errorf("%w (%s)", ErrPending, strings.Join(pending, "; "))
	}
	return nil
}

var errStopping = errors.New("contacts: stopping")

// loadIndex is account's index on disk if it records c's address and sub,
// every directory down to photos/ checked first. Anything else (none,
// unreadable, another grant's, a directory that isn't ours) deletes the
// account's cache, and the first pass rebuilds it: nil, or the deletion's
// error.
func (b *Book) loadIndex(name string, c state.Contact) (*Index, error) {
	dir := filepath.Join(b.o.CacheRoot, name)
	err := checkDirs(b.o.CacheRoot, name, photosDir)
	var raw []byte
	if err == nil {
		raw, err = readPrivate(filepath.Join(dir, indexFile), MaxIndex)
	}
	if err == nil {
		idx, err := parseIndex(raw)
		if err == nil && idx.Address == c.Address && idx.Sub == c.Sub {
			if err := sweepTemps(b.o.CacheRoot, name); err != nil {
				b.logf("contacts %s: %v", name, err) // the first pass tries again
			}
			return idx, nil
		}
	}
	return nil, removeAccount(b.o.CacheRoot, name)
}

// join waits, up to wait in all, for every cancelled worker to finish,
// on this goroutine alone; it returns the accounts of those still
// finishing, which stay draining for the next join.
func (b *Book) join(wait time.Duration) map[string]bool {
	b.mu.Lock()
	ws := slices.Clone(b.draining)
	b.mu.Unlock()
	if len(ws) > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
	wait:
		for _, w := range ws {
			select {
			case <-w.done:
			case <-t.C:
				break wait
			}
		}
	}
	busy := map[string]bool{}
	b.mu.Lock()
	b.draining = slices.DeleteFunc(b.draining, func(w *worker) bool {
		select {
		case <-w.done:
			return true
		default:
			busy[w.name] = true
			return false
		}
	})
	b.mu.Unlock()
	return busy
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

// publish makes idx, just renamed into place as index.json, w's
// account's index in memory, whether or not w is still its worker: what
// is on disk is what's served. Only not for an account that's off, or on
// for another grant, whose cache Apply deletes.
func (b *Book) publish(w *worker, idx *Index) {
	b.mu.Lock()
	a := b.accounts[w.name]
	ok := a != nil && a.address == idx.Address && a.sub == idx.Sub
	if ok {
		a.index = idx
	}
	b.mu.Unlock()
	if ok {
		b.indexed([]string{w.name})
	}
}

// indexed tells OnIndex of each account whose index changed; never under
// b.mu.
func (b *Book) indexed(accounts []string) {
	if b.o.OnIndex == nil {
		return
	}
	for _, a := range accounts {
		b.o.OnIndex(a)
	}
}

// setHealth records w's account's health, if w is still its worker, and
// tells OnChange when that changed it.
func (b *Book) setHealth(w *worker, h string) {
	b.mu.Lock()
	a := b.current(w)
	changed := a != nil && a.health != h
	if changed {
		a.health = h
	}
	b.mu.Unlock()
	if changed && b.o.OnChange != nil {
		b.o.OnChange(w.name)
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
// false when it names no such address. A photo is named only when
// OpenPhoto would open it.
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
	if r, ok := idx.Photos[e.Photo]; ok && e.Photo != "" && r.File != "" && isPhoto(b.o.CacheRoot, account, r.File) {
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
// every directory down to it checked, and a regular file of ours, 0600,
// never through a symlink. The caller closes it.
func (b *Book) OpenPhoto(account, hash string) (*os.File, error) {
	if !b.Named(account, hash) {
		return nil, ErrNoPhoto
	}
	p := photoPath(b.o.CacheRoot, account, hash)
	if p == "" {
		return nil, ErrNoPhoto
	}
	f, err := openPrivate(p)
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
