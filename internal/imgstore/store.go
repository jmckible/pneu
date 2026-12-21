// Package imgstore keeps what the image proxy fetched (docs/trackers.md,
// step 4b): the ledger that says a generation was handled, each
// generation's cache and its index, eviction, and the loader that starts
// and coalesces fetches. It fetches nothing itself: every fetch is the
// Fetcher's (internal/imgproxy). Nothing it logs holds a URL, a host or a
// fetch's error.
package imgstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/imgproxy"
	"github.com/jmckible/pneu/internal/unsub"
)

// Fetcher is what the store needs of *imgproxy.Fetcher: the URL contract
// alone, and a fetch under a message's budget.
type Fetcher interface {
	Check(rawURL string) string
	Fetch(ctx context.Context, account string, m *imgproxy.MessageBudget, rawURL string) imgproxy.Result
}

// Options configure a Store.
type Options struct {
	// StateDir holds the ledgers, one file per account
	// ($XDG_STATE_HOME/pneu/img); CacheDir the generations
	// ($XDG_CACHE_HOME/pneu/img). Both absolute, made 0700.
	StateDir, CacheDir string
	Fetcher            Fetcher
	// Context is the server's: when it ends, so do the store's fetches,
	// and nothing starts after. Nil is context.Background (Close alone).
	Context context.Context
	// CacheBytes is the cache's size budget; 0 is DefaultCacheBytes.
	CacheBytes int64
	// Wait is how long Load waits for the fetches it was asked about; 0 is
	// DefaultWait.
	Wait time.Duration
}

const (
	DefaultCacheBytes = 1 << 30
	DefaultWait       = 3 * time.Second
	// MaxQueued bounds the fetches started and not yet returned, over the
	// whole store: past it a URL is answered Retry, unrecorded.
	MaxQueued = 256
	// MaxFailures bounds the failures an index records; past it one is
	// answered and not recorded. Successes are always recorded (there are
	// at most imgproxy.MaxURLs).
	MaxFailures = 140
)

// State is a message's (a frame's generation's) state: a function of the
// ledger and Gmail's time, never of how far a prefetch has got.
type State string

const (
	Legacy  State = "legacy"  // no proxy start, or every file before it: the page loads by itself
	Evicted State = "evicted" // in the ledger, its directory gone: the page loads by itself
	Pending State = "pending" // came under the proxy, not in the ledger: cache only
	Scanned State = "scanned" // in the ledger, its directory there: cache only
	Held    State = "held"    // spam or trash: nothing until the click
)

// The two kinds of recorded failure.
const (
	Final = "final" // about the URL or its answer: never asked again while the index lives
	Retry = "retry" // tried again only when a request says retry
)

// Kind is how a failure category is kept: Final or Retry, recorded in the
// index; "" for an outcome that says nothing of the URL (budget, busy,
// no-table, and ok, which isn't a failure), answered Retry and never
// recorded.
func Kind(cat string) string {
	switch cat {
	case imgproxy.CatRefusedAddress, imgproxy.CatRefusedPort, imgproxy.CatRefusedListed, imgproxy.CatRedirect,
		imgproxy.CatPartial, imgproxy.CatEncoding, imgproxy.CatSize, imgproxy.CatType, "http-4xx":
		return Final
	case imgproxy.CatOK, imgproxy.CatBudget, imgproxy.CatBusy, imgproxy.CatNoTable:
		return ""
	}
	return Retry
}

// Gen is a frame's generation: hex(sha256(msgid ‖ 0 ‖ where ‖ 0 ‖
// sha256(content))), where "body" or an attachment's part number in
// decimal, content the bytes the server hands the page for that frame. A
// Message-ID never holds NUL (web refuses one).
func Gen(msgid, where string, content []byte) string {
	c := sha256.Sum256(content)
	h := sha256.New()
	h.Write([]byte(msgid))
	h.Write([]byte{0})
	h.Write([]byte(where))
	h.Write([]byte{0})
	h.Write(c[:])
	return hex.EncodeToString(h.Sum(nil))
}

// ValidGen: exactly 64 lowercase hex digits.
func ValidGen(g string) bool {
	if len(g) != 64 {
		return false
	}
	for i := 0; i < len(g); i++ {
		if c := g[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ParseN reads an image's number as a URL names it: a canonical decimal
// ("0", or no leading zero, no sign, no exponent) below imgproxy.MaxURLs.
func ParseN(s string) (int, bool) {
	if s == "" || len(s) > 2 || len(s) == 2 && s[0] == '0' {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, n < imgproxy.MaxURLs
}

// Store is the ledger and the cache, for every account.
type Store struct {
	state, cache string
	fetch        Fetcher
	limit        int64
	wait         time.Duration
	ctx          context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup

	// mu orders before any generation's lock is waited for, never after.
	mu     sync.Mutex
	closed bool
	gens   map[string]*gen
	queued int
	sizes  map[string]genSize
	total  int64

	evictMu sync.Mutex

	ledgerMu sync.Mutex
	ledgers  map[string]*ledger

	// dirMu guards synced: the directories synced, this process, since
	// they last gained an entry (owe, settle).
	dirMu  sync.Mutex
	synced map[string]bool

	// afterIndex runs between Open's index read and its file open;
	// measured between a generation's measurement and its publication;
	// fetching as a worker starts, before its context check; prefetched
	// between Prefetch's wait and its finish; replacing between a
	// replacement's rename and its new directory; ledgerFaults before and
	// after a ledger write. Tests only.
	afterIndex   func()
	measured     func(key string)
	fetching     func(u string)
	prefetched   func()
	replacing    func()
	ledgerFaults func(written bool) error
}

// gen is one generation while something holds it: a request, a fetch in
// flight or an eviction. mu is the generation's lock.
type gen struct {
	account, name string
	refs          int // under Store.mu

	mu     sync.Mutex
	loaded bool
	idx    *index
	budget *imgproxy.MessageBudget
	next   int
	calls  map[string]*call
	// reserve bounds the URLs the budget will have spent once every call
	// in flight returns: what was spent when they started, and one each.
	reserve int
}

func (g *gen) key() string { return g.account + "/" + g.name }

// call is one fetch in flight, which every request asking for its URL
// waits on. Once done, kind is "" when its outcome is in the index, else
// what it was answered unrecorded (Final or Retry); storage, that a file
// or an index couldn't be written (not budget, busy or shutdown, which say
// nothing went wrong here), so Prefetch writes no ledger line after it.
type call struct {
	done    chan struct{}
	kind    string
	storage bool
}

var errName = errors.New("imgstore: not an account or a generation")

// New opens the store, making its directories, summing the cache and
// evicting past the budget.
func New(o Options) (*Store, error) {
	if !filepath.IsAbs(o.StateDir) || !filepath.IsAbs(o.CacheDir) || o.Fetcher == nil {
		return nil, errors.New("imgstore: needs absolute directories and a fetcher")
	}
	for _, d := range []string{o.StateDir, o.CacheDir} {
		if err := makeRoot(d); err != nil {
			return nil, err
		}
	}
	s := &Store{
		state: o.StateDir, cache: o.CacheDir, fetch: o.Fetcher,
		limit: o.CacheBytes, wait: o.Wait,
		gens: map[string]*gen{}, sizes: map[string]genSize{}, ledgers: map[string]*ledger{},
		synced: map[string]bool{},
	}
	if s.limit <= 0 {
		s.limit = DefaultCacheBytes
	}
	if s.wait <= 0 {
		s.wait = DefaultWait
	}
	parent := o.Context
	if parent == nil {
		parent = context.Background()
	}
	s.ctx, s.cancel = context.WithCancel(parent)
	s.scan()
	s.evict()
	return s, nil
}

// Close cancels the fetches in flight and waits for them. Nothing starts
// after it.
func (s *Store) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
}

// ensureDir makes p, a directory of ours: 0700, not a symlink. made is
// each directory it made, p's ancestors included, outermost first.
func ensureDir(p string) (made []string, err error) {
	for d := p; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(d); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		made = append([]string{d}, made...)
		if filepath.Dir(d) == d {
			break
		}
	}
	if err := os.MkdirAll(p, 0o700); err != nil {
		return nil, err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, errors.New("imgstore: " + p + " isn't a directory")
	}
	if fi.Mode().Perm() != 0o700 {
		return made, os.Chmod(p, 0o700)
	}
	return made, nil
}

// makeRoot makes a root of the store's, and syncs the directory that
// gained each entry it made: a ledger or an index synced under a root a
// power cut takes back is no more on disk than one never written.
func makeRoot(p string) error {
	made, err := ensureDir(p)
	if err != nil {
		return err
	}
	for _, d := range made {
		if err := syncDir(filepath.Dir(d)); err != nil {
			return err
		}
	}
	return nil
}

// owe says dir gained an entry (a ledger file, an account's directory,
// .at): it is synced again before anything that depends on that entry is
// taken as written.
func (s *Store) owe(dir string) {
	s.dirMu.Lock()
	defer s.dirMu.Unlock()
	delete(s.synced, dir)
}

// settle syncs dir unless it has been, this process, since it last gained
// an entry; one whose sync fails stays owed. Every directory is synced
// once a process, so an entry an earlier one made and never synced is
// covered too.
func (s *Store) settle(dir string) error {
	s.dirMu.Lock()
	defer s.dirMu.Unlock()
	if s.synced[dir] {
		return nil
	}
	if err := syncDir(dir); err != nil {
		return err
	}
	s.synced[dir] = true
	return nil
}

func (s *Store) genDir(account, name string) string { return filepath.Join(s.cache, account, name) }

func (s *Store) acquire(account, name string) *gen {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := account + "/" + name
	g := s.gens[k]
	if g == nil {
		g = &gen{account: account, name: name, calls: map[string]*call{}}
		s.gens[k] = g
	}
	g.refs++
	return g
}

func (s *Store) release(g *gen) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g.refs--; g.refs == 0 {
		delete(s.gens, g.key())
	}
}

// Ask is one request for a frame's images.
type Ask struct {
	Account, Gen string
	// Content is the frame's content (/body's html, or the attachment's
	// bytes): a URL is taken only if it occurs in it whole, as written or
	// with entities decoded once.
	Content string
	URLs    []string
	// Retry starts a URL whose recorded failure is Retry again.
	Retry bool
	// Start: false starts nothing, writes only what loading the generation
	// does (load), and answers what it has (auto, for a state that doesn't
	// load by itself).
	Start bool
}

// Answer is the generation's whole maps, as its index holds them, with
// this request's unrecorded answers among the failures. More: a URL it
// asked for is still in flight.
type Answer struct {
	Images map[string]int    // URL → the image's number
	Failed map[string]string // URL → Final or Retry
	More   bool
}

// Load starts what the index lacks among a.URLs, waits up to the store's
// wait (or ctx) for the fetches they joined, and answers the maps. A fetch
// runs under the store's own context, not ctx: a request that gives up
// leaves it running, and asking again costs nothing.
func (s *Store) Load(ctx context.Context, a Ask) (Answer, error) {
	if !config.ValidName(a.Account) || !ValidGen(a.Gen) {
		return Answer{}, errName
	}
	urls := make([]string, 0, len(a.URLs))
	seen := map[string]bool{}
	for _, u := range a.URLs {
		if !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	g := s.acquire(a.Account, a.Gen)
	defer s.release(g)
	watch := map[string]*call{}
	answered := map[string]string{}
	g.mu.Lock()
	wrote, err := s.load(g)
	if err == nil && a.Start {
		var started bool
		started, err = s.start(g, a, urls, watch, answered)
		wrote = wrote || started
	} else if err == nil {
		for _, u := range urls {
			if c := g.calls[u]; c != nil {
				watch[u] = c
			}
		}
	}
	if wrote {
		s.resize(a.Account, a.Gen)
	}
	g.mu.Unlock()
	if wrote {
		s.evict()
	}
	if err != nil {
		return Answer{}, err
	}
	if len(watch) > 0 {
		t := time.NewTimer(s.wait)
		defer t.Stop()
	wait:
		for _, c := range watch {
			select {
			case <-c.done:
			case <-t.C:
				break wait
			case <-ctx.Done():
				break wait
			}
		}
	}
	g.mu.Lock()
	ans := g.idx.answer()
	for u, c := range watch {
		select {
		case <-c.done:
			if c.kind != "" {
				answered[u] = c.kind
			}
		default:
			ans.More = true
		}
	}
	for u, k := range answered {
		if _, ok := g.idx.urls[u]; !ok {
			ans.Failed[u] = k
		}
	}
	g.mu.Unlock()
	return ans, nil
}

// start, under g's lock: each URL in flight is joined; one the index
// answers is left to it; one that doesn't occur in the content is
// answered Final, unrecorded (the index holds only what the message
// holds); one that fails the contract is recorded; the rest start, within
// MaxQueued, once the index's reservation for them is on disk. wrote says
// the index was written.
func (s *Store) start(g *gen, a Ask, urls []string, watch map[string]*call, answered map[string]string) (bool, error) {
	content := a.Content
	decoded, decodedDone := "", false
	var todo []string
	var undo []prior
	for _, u := range urls {
		if c := g.calls[u]; c != nil {
			watch[u] = c
			continue
		}
		if e, ok := g.idx.urls[u]; ok && (e.ok() || Kind(e.fail) == Final || !a.Retry) {
			continue
		}
		if u == "" || len(u) > maxURLBytes || !utf8.ValidString(u) {
			// No index could name it: its reader would refuse the key.
			answered[u] = Final
			continue
		}
		if !decodedDone {
			decoded, decodedDone = decodeOnce(content), true
		}
		if !occurs(content, u) && (decoded == content || !occurs(decoded, u)) {
			answered[u] = Final
			continue
		}
		if cat := s.fetch.Check(u); cat != imgproxy.CatOK {
			p := g.prior(u)
			switch k := Kind(cat); {
			case k == "":
				answered[u] = Retry
			case g.record(u, cat):
				undo = append(undo, p)
			default:
				answered[u] = k
			}
			continue
		}
		todo = append(todo, u)
	}
	s.mu.Lock()
	n := 0
	if !s.closed && s.ctx.Err() == nil {
		n = max(0, min(len(todo), MaxQueued-s.queued))
	}
	s.queued += n
	g.refs += n
	s.wg.Add(n)
	s.mu.Unlock()
	for _, u := range todo[n:] {
		answered[u] = Retry
	}
	todo = todo[:n]
	reserve := g.reserve
	if len(todo) > 0 {
		// What the batch adds to the reservation is its own fetches, none
		// admitted yet; those already in flight are bounded as they were.
		urls, _ := g.budget.Used()
		g.reserve = urls + len(todo)
		if len(g.calls) > 0 {
			g.reserve = min(reserve, urls+len(g.calls)) + len(todo)
		}
	}
	for _, u := range todo {
		c := &call{done: make(chan struct{})}
		g.calls[u] = c
		watch[u] = c
	}
	if len(todo) == 0 && len(undo) == 0 {
		return false, nil
	}
	if err := s.commit(g); err != nil {
		// The reservation isn't on disk: start nothing, and what was
		// recorded isn't either.
		g.restore(undo)
		g.reserve = reserve
		for _, u := range todo {
			delete(g.calls, u)
			delete(watch, u)
			answered[u] = Retry
		}
		s.mu.Lock()
		s.queued -= n
		g.refs -= n
		s.mu.Unlock()
		s.wg.Add(-n)
		return false, err
	}
	for _, u := range todo {
		go s.run(g, u, g.calls[u])
	}
	return true, nil
}

// run is one fetch: its outcome is recorded under g's lock, the index
// committed (exact once nothing is in flight), its place in the queue
// given back, and only then is it done: whoever has its answer finds the
// queue without it.
func (s *Store) run(g *gen, u string, c *call) {
	defer s.wg.Done()
	if s.fetching != nil {
		s.fetching(u)
	}
	// Shutdown may have begun since start committed: a fetch not begun is
	// never begun (Fetch could still admit it), and is answered as one the
	// shutdown ended.
	var res imgproxy.Result
	if s.ctx.Err() == nil {
		res = s.fetch.Fetch(s.ctx, g.account, g.budget, u)
	}
	g.mu.Lock()
	p := g.prior(u)
	switch {
	case s.ctx.Err() != nil:
		// Our own shutdown says nothing of the URL.
		c.kind = Retry
	case res.Cat == imgproxy.CatOK:
		if err := s.keep(g, u, res); err != nil {
			c.kind = Retry
			c.storage = err != errNotKept
		}
	default:
		switch k := Kind(res.Cat); {
		case k == "":
			c.kind = Retry
		case !g.record(u, res.Cat):
			c.kind = k
		}
	}
	delete(g.calls, u)
	if err := s.commit(g); err != nil {
		// Only what a committed index names is answered: the outcome is
		// dropped from memory too, and the URL may be asked for again.
		g.restore([]prior{p})
		c.kind = Retry
		c.storage = true
		log.Printf("imgstore: %s: an index write failed", g.account)
	}
	s.resize(g.account, g.name)
	g.mu.Unlock()
	s.mu.Lock()
	s.queued--
	s.mu.Unlock()
	close(c.done)
	s.evict()
	s.release(g)
}

// prior is a URL's entry before a change, to put back if the index that
// would hold the change isn't committed.
type prior struct {
	u   string
	e   entry
	had bool
}

func (g *gen) prior(u string) prior {
	e, had := g.idx.urls[u]
	return prior{u, e, had}
}

func (g *gen) restore(ps []prior) {
	for _, p := range ps {
		if p.had {
			g.idx.urls[p.u] = p.e
		} else {
			delete(g.idx.urls, p.u)
		}
	}
}

// record keeps a failure for u: it replaces a failure already there and
// never a success, and a new one only while there are fewer than
// MaxFailures. False: not recorded.
func (g *gen) record(u, cat string) bool {
	if old, ok := g.idx.urls[u]; ok {
		if !old.ok() {
			g.idx.urls[u] = entry{fail: cat}
		}
		return true
	}
	if g.idx.failures() >= MaxFailures {
		return false
	}
	g.idx.urls[u] = entry{fail: cat}
	return true
}

// errNotKept is a result keep refuses: not one the fetcher gives, or a
// number past the generation's last.
var errNotKept = errors.New("imgstore: not an image to keep")

// keep writes a fetched image as the generation's next number, to a temp
// name and renamed; the caller commits the index. A number is never given
// twice while the index lives. Any error but errNotKept is storage's.
func (s *Store) keep(g *gen, u string, res imgproxy.Result) error {
	if !rasterType(res.Type) || len(res.Body) == 0 || len(res.Body) > imgproxy.MaxImageBytes || g.next >= imgproxy.MaxURLs {
		return errNotKept
	}
	dir, err := s.mkGenDir(g)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	_, err = f.Write(res.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, strconv.Itoa(g.next)))
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	g.idx.urls[u] = entry{n: g.next, typ: res.Type, size: int64(len(res.Body))}
	g.next++
	return nil
}

func (s *Store) mkGenDir(g *gen) (string, error) {
	switch err := os.Mkdir(filepath.Join(s.cache, g.account), 0o700); {
	case err == nil:
		s.owe(s.cache)
	case !errors.Is(err, fs.ErrExist):
		return "", err
	}
	dir := s.genDir(g.account, g.name)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return dir, nil
}

// fetchMostBytes is the most one fetch reads: one body, to the byte past
// an image's most that tells it is over (redirects' bodies are never read).
const fetchMostBytes = imgproxy.MaxImageBytes + 1

// commit writes g's index, temp and rename. With fetches in flight it is
// dirty, its URLs those spent and those in flight not yet admitted, its
// bytes those spent and each fetch in flight at the most it may read,
// within the message's budget (what a crash or a failed commit leaves
// stands as spent); with none, the budget's exact figures. An index its
// own reader would refuse isn't written.
func (s *Store) commit(g *gen) error { return s.commitIndex(g, false) }

// commitIndex is commit, and with synced the index file is synced before
// its rename and its directory and the account's after it, and the cache
// root, which holds the account's directory's entry (settle), so a ledger
// line written next never names a generation whose index a power cut
// takes back (Prefetch).
func (s *Store) commitIndex(g *gen, synced bool) error {
	urls, bytes := g.budget.Used()
	ix := g.idx
	ix.dirty = len(g.calls) > 0
	ix.usedURLs, ix.usedBytes = urls, bytes
	if ix.dirty {
		g.reserve = min(g.reserve, urls+len(g.calls))
		ix.usedURLs = min(imgproxy.MaxURLs, max(urls, g.reserve))
		ix.usedBytes = min(imgproxy.MaxMessageBytes, bytes+int64(len(g.calls))*fetchMostBytes)
	}
	b := ix.marshal()
	if len(b) > maxIndexBytes {
		return errBadIndex
	}
	dir, err := s.mkGenDir(g)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-index-")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil && synced {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, indexName))
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	if synced {
		if err := syncDir(dir); err != nil {
			return err
		}
		if err := syncDir(filepath.Dir(dir)); err != nil {
			return err
		}
		return s.settle(s.cache)
	}
	return nil
}

// syncDir is the directory fsync; tests replace it.
var syncDir = func(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// load reads g's index once while g is held, and says whether it changed
// anything on disk. None is an empty index, and a file no entry names is
// removed. One that is there and can't be read (or parsed) is an empty
// index too, nothing mapped, and replaced as a unit: the directory is
// renamed aside, as eviction does, removed, and an empty one made in its
// place. So a GET that opened the old directory reads only the old files,
// and no number is given under an index a reader may hold. A dirty one is
// what a crash or a failed commit left: its URLs stand as reserved, its
// bytes (each fetch then in flight counted at its most: commit) are the
// larger of what it says and what its entries sum to, and it is written
// back.
func (s *Store) load(g *gen) (bool, error) {
	if g.loaded {
		return false, nil
	}
	dir := s.genDir(g.account, g.name)
	g.idx = newIndex()
	changed := false
	b, err := readIndex(os.DirFS(dir))
	if err == nil {
		var ix *index
		if ix, err = parseIndex(b); err == nil {
			g.idx = ix
		}
	}
	switch {
	case err == nil, errors.Is(err, fs.ErrNotExist):
		changed = sweep(dir, g.idx)
	default:
		if err := s.replace(g); err != nil {
			return false, err
		}
		changed = true
	}
	dirty := g.idx.dirty
	if dirty {
		var sum int64
		for _, e := range g.idx.urls {
			sum += e.size
		}
		g.idx.usedBytes = max(g.idx.usedBytes, min(sum, imgproxy.MaxMessageBytes))
	}
	g.next = nextNumber(g.idx)
	g.budget = imgproxy.NewMessageBudget(g.idx.usedURLs, g.idx.usedBytes)
	g.reserve = g.idx.usedURLs
	g.loaded = true
	if dirty {
		return true, s.commit(g)
	}
	return changed, nil
}

// replace renames g's directory aside, removes it, and makes an empty one
// in its place.
func (s *Store) replace(g *gen) error {
	aside := filepath.Join(s.cache, g.account, evictPrefix+g.name+"-"+randomHex())
	if err := os.Rename(s.genDir(g.account, g.name), aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if s.replacing != nil {
		s.replacing()
	}
	os.RemoveAll(aside)
	_, err := s.mkGenDir(g)
	return err
}

// nextNumber is the number after the highest the index names.
func nextNumber(ix *index) int {
	n := 0
	for _, e := range ix.urls {
		if e.ok() {
			n = max(n, e.n+1)
		}
	}
	return n
}

// sweep removes every file in dir but the index and the images it names,
// and says whether it removed one. A directory that isn't there, or can't
// be listed, has nothing swept.
func sweep(dir string, ix *index) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	named := map[string]bool{indexName: true}
	for _, e := range ix.urls {
		if e.ok() {
			named[strconv.Itoa(e.n)] = true
		}
	}
	removed := false
	for _, e := range ents {
		if !named[e.Name()] && !e.IsDir() && os.Remove(filepath.Join(dir, e.Name())) == nil {
			removed = true
		}
	}
	return removed
}

// Maps is a generation's committed maps, for /body: read from disk,
// without its lock. A generation with no index, or one that can't be
// read, has none.
func (s *Store) Maps(account, name string) (images map[string]int, failed map[string]string) {
	ix := newIndex()
	if config.ValidName(account) && ValidGen(name) {
		if b, err := readIndex(os.DirFS(s.genDir(account, name))); err == nil {
			if p, err := parseIndex(b); err == nil {
				ix = p
			}
		}
	}
	a := ix.answer()
	return a.Images, a.Failed
}

// Open is image n of a generation, as GET /img serves it: the
// generation's directory opened once, and the committed index and the
// file it names both read through that handle, so an eviction and a
// reload under the same name can't put another file behind an old entry.
// A file whose size isn't the index's isn't served. It takes no lock. The
// caller closes the file.
func (s *Store) Open(account, name string, n int) (f *os.File, typ string, size int64, ok bool) {
	if !config.ValidName(account) || !ValidGen(name) || n < 0 || n >= imgproxy.MaxURLs {
		return nil, "", 0, false
	}
	root, err := os.OpenRoot(s.genDir(account, name))
	if err != nil {
		return nil, "", 0, false
	}
	defer root.Close()
	b, err := readIndex(root.FS())
	if err != nil {
		return nil, "", 0, false
	}
	ix, err := parseIndex(b)
	if err != nil {
		return nil, "", 0, false
	}
	var e entry
	found := false
	for _, x := range ix.urls {
		if x.ok() && x.n == n {
			e, found = x, true
			break
		}
	}
	if !found {
		return nil, "", 0, false
	}
	if s.afterIndex != nil {
		s.afterIndex()
	}
	f, err = root.OpenFile(strconv.Itoa(n), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", 0, false
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != e.size {
		f.Close()
		return nil, "", 0, false
	}
	return f, e.typ, e.size, true
}

// State is a frame's state (docs/trackers.md, "Settled"). newest is the
// message's newest file time, false when it can't be read; it is asked
// only when the account has a start. A recorded generation's directory is
// looked at under its lock (D5): a replacement renames it aside before it
// makes the empty one, and no answer is given from between the two. That
// lock is held only for short work on disk, never across a fetch.
func (s *Store) State(account, name string, held bool, newest func() (time.Time, bool)) State {
	if held {
		return Held
	}
	if !config.ValidName(account) || !ValidGen(name) {
		return Pending
	}
	start, bad, recorded := s.ledgerView(account, name)
	switch {
	case bad:
		return Pending
	case start == 0:
		return Legacy
	}
	t, ok := newest()
	if !ok {
		return Pending
	}
	if Before(t, start) {
		return Legacy
	}
	if !recorded {
		return Pending
	}
	g := s.acquire(account, name)
	g.mu.Lock()
	_, err := os.Lstat(s.genDir(account, name))
	g.mu.Unlock()
	s.release(g)
	if errors.Is(err, fs.ErrNotExist) {
		return Evicted
	}
	return Scanned
}

// maxFiles bounds the copies of one message whose times are read, as
// attention and unsubscribe bound theirs.
const maxFiles = 8

// Newest is the newest of a message's files' times (Gmail's internalDate:
// lieer sets it), each opened through the maildir (unsub.Open: nothing
// outside it, no symlink out). False when there is none, more than
// maxFiles, or one that can't be read: a message with a start and no time
// is pending, never legacy. The newest decides, where attention's arrival
// takes the oldest: here the failure to avoid is a fetch at open for mail
// that came under the proxy (a reused Message-ID beside an old file).
func Newest(maildir string, files []string) (time.Time, bool) {
	if len(files) == 0 || len(files) > maxFiles {
		return time.Time{}, false
	}
	var newest time.Time
	for _, name := range files {
		f, err := unsub.Open(maildir, name)
		if err != nil {
			return time.Time{}, false
		}
		fi, err := f.Stat()
		f.Close()
		if err != nil {
			return time.Time{}, false
		}
		if t := fi.ModTime(); t.After(newest) {
			newest = t
		}
	}
	return newest, true
}
