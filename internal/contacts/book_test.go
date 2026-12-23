package contacts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/google/googletest"
	"github.com/jmckible/pneu/internal/push/state"
	"github.com/jmckible/pneu/internal/remote"
	"github.com/jmckible/pneu/internal/testmem"
)

// rig is a book on the fake Google, its clock and a temp cache, with a
// pass's end announced on passes.
type rig struct {
	t      *testing.T
	f      *googletest.Fake
	root   string
	b      *Book
	gen    uint64
	passes chan string
	ended  map[string]int // passes ended and not yet waited for
	inPass atomic.Int32

	mu   sync.Mutex
	logs []string
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, f: googletest.New(t), root: filepath.Join(t.TempDir(), "cache", "pneu", "contacts"),
		passes: make(chan string, 100), ended: map[string]int{}}
	r.b = r.book(0)
	return r
}

// book is a new book on r's fake and cache, its first pass after jitter.
func (r *rig) book(jitter time.Duration) *Book {
	b := NewBook(BookOptions{
		API:       r.f.API(),
		CacheRoot: r.root,
		Clock:     r.f.Clock,
		Jitter:    func() time.Duration { return jitter },
		Logf: func(f string, a ...any) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.logs = append(r.logs, fmt.Sprintf(f, a...))
		},
	})
	b.joinWait = time.Minute // only a worker held on purpose is still finishing
	b.beforePass = func(string) { r.inPass.Add(1) }
	b.afterPass = func(a string) { r.inPass.Add(-1); r.passes <- a }
	r.t.Cleanup(b.Stop)
	return b
}

// grant is a contacts grant for a new user at email, through the fake's
// consent.
func (r *rig) grant(email string) state.Contact {
	r.t.Helper()
	r.f.AddUser(email)
	c, err := google.NewConsent(r.f.Credentials(), google.Contacts, email)
	if err != nil {
		r.t.Fatal(err)
	}
	raw, err := r.f.Approve(c.URL(), email)
	if err != nil {
		r.t.Fatal(err)
	}
	q, _ := remote.ParseCallback(raw)
	code, err := c.Callback(q)
	if err != nil {
		r.t.Fatal(err)
	}
	tok, err := r.f.API().Exchange(context.Background(), c, code)
	if err != nil {
		r.t.Fatal(err)
	}
	return state.Contact{State: state.On, Address: email, Sub: tok.Identity.Sub, Refresh: tok.Refresh, Granted: r.f.Clock.Now()}
}

func (r *rig) apply(b *Book, accounts map[string]state.Contact) {
	r.t.Helper()
	if err := r.tryApply(b, accounts); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) tryApply(b *Book, accounts map[string]state.Contact) error {
	r.gen++
	return b.Apply(state.ContactsSnapshot{Contacts: state.Contacts{Generation: r.gen, Client: r.f.ClientID, Accounts: accounts}}, r.f.Credentials())
}

// waitPass waits for a pass of account to end, one not yet waited for.
func (r *rig) waitPass(account string) {
	r.t.Helper()
	for {
		if r.ended[account] > 0 {
			r.ended[account]--
			return
		}
		select {
		case a := <-r.passes:
			r.ended[a]++
		case <-time.After(20 * time.Second):
			r.t.Fatalf("no pass of %s", account)
		}
	}
}

// next advances the clock by d once a worker waits on it, and waits for
// account's pass.
func (r *rig) next(account string, d time.Duration) {
	r.t.Helper()
	r.waitWaiting()
	r.f.Clock.Advance(d)
	r.waitPass(account)
}

func (r *rig) waitWaiting() {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for r.f.Clock.Waiters() == 0 {
		if time.Now().After(deadline) {
			r.t.Fatal("no worker waiting")
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *rig) logged() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.logs, "\n")
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

// person is a saved contact with a photo at path on the photo host, whose
// answer is a.
func (r *rig) person(name, email, path string, a googletest.PhotoAnswer) google.Person {
	p := googletest.Contact(name, email)
	if path != "" {
		p.Photos = []google.Photo{{URL: r.f.SetPhoto(google.PhotoHosts()[0], path, a), Meta: google.Meta{Primary: true, Source: google.SourceProfile}}}
	}
	return p
}

// A pass lists both lists, commits the index to disk and memory, and
// fetches its photos into the cache, all private; the read API answers
// from it.
func TestPass(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com",
		r.person("Ada Example", "ada@example.com", "/ada", googletest.JPEGPhoto(40, 40)),
		googletest.Contact("Ben Example", "ben@example.com"))
	r.f.SetOtherContacts("me@example.com", googletest.Contact("Cy Other", "cy@example.com"))
	if h := r.b.Health("personal"); h != control.ContactsOff {
		t.Fatal(h)
	}
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	if h := r.b.Health("personal"); h != control.ContactsOK {
		t.Fatalf("health %s: %s", h, r.logged())
	}
	ada, ok := r.b.Lookup("personal", "ADA@example.com")
	if !ok || ada.Name != "Ada Example" || !ada.Saved || !ValidHash(ada.Photo) {
		t.Fatalf("%+v %v", ada, ok)
	}
	if cy, ok := r.b.Lookup("personal", "cy@example.com"); !ok || cy.Saved || cy.Photo != "" || cy.Name != "Cy Other" {
		t.Fatalf("%+v", cy)
	}
	if _, ok := r.b.Lookup("work", "ada@example.com"); ok {
		t.Fatal("another account's index")
	}
	saved := r.b.Saved("personal")
	if len(saved) != 2 || saved[0] != (SavedContact{"Ada Example", "ada@example.com"}) || saved[1].Address != "ben@example.com" {
		t.Fatalf("%v", saved)
	}
	if !r.b.Named("personal", ada.Photo) || r.b.Named("personal", strings.Repeat("0", 64)) || r.b.Named("work", ada.Photo) {
		t.Fatal("Named")
	}
	f, err := r.b.OpenPhoto("personal", ada.Photo)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := r.b.OpenPhoto("personal", "../index"); err != ErrNoPhoto {
		t.Fatal(err)
	}
	dir := filepath.Join(r.root, "personal")
	for _, d := range []string{r.root, dir, filepath.Join(dir, photosDir)} {
		if m := mode(t, d); !m.IsDir() || m.Perm() != 0o700 {
			t.Fatalf("%s: %v", d, m)
		}
	}
	for _, p := range []string{filepath.Join(dir, indexFile), filepath.Join(dir, photosDir, ada.Photo+".jpg")} {
		if m := mode(t, p); !m.IsRegular() || m.Perm() != 0o600 {
			t.Fatalf("%s: %v", p, m)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(dir, indexFile))
	idx, err := parseIndex(raw)
	if err != nil || idx.Address != "me@example.com" || idx.Sub != c.Sub || len(idx.Photos) != 1 {
		t.Fatalf("%v %+v", err, idx)
	}
	// One budget for both lists, the refresh once.
	if r.f.Calls(google.OpConnections) != 1 || r.f.Calls(google.OpOtherContacts) != 1 || r.f.Calls(google.OpRefresh) != 1 {
		t.Fatal("calls")
	}
	// A photo file removed by hand: Lookup has no photo until a pass.
	os.Remove(filepath.Join(dir, photosDir, ada.Photo+".jpg"))
	if p, _ := r.b.Lookup("personal", "ada@example.com"); p.Photo != "" {
		t.Fatal("a photo with no file")
	}
	if _, err := r.b.OpenPhoto("personal", ada.Photo); err != ErrNoPhoto {
		t.Fatal(err)
	}
	r.next("personal", Every)
	if p, _ := r.b.Lookup("personal", "ada@example.com"); p.Photo != ada.Photo {
		t.Fatal("not fetched again")
	}
	if logs := r.logged(); strings.Contains(logs, "example.com") || strings.Contains(logs, "Ada") || strings.Contains(logs, "1//") {
		t.Fatalf("logged %q", logs)
	}
	var nilBook *Book
	if _, ok := nilBook.Lookup("personal", "a@example.com"); ok || nilBook.Saved("x") != nil || nilBook.Named("x", ada.Photo) ||
		nilBook.Health("x") != control.ContactsOff {
		t.Fatal("nil book")
	}
	if _, err := nilBook.OpenPhoto("x", ada.Photo); err != ErrNoPhoto {
		t.Fatal(err)
	}
}

// Health: starting until a pass ends, then what the pass found; a failed
// list keeps the old index whole, in memory and on disk.
func TestHealthAndFailedList(t *testing.T) {
	r := newRig(t)
	r.b = r.book(30 * time.Second)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", googletest.Contact("Ada Example", "ada@example.com"))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	if h := r.b.Health("personal"); h != control.ContactsStarting {
		t.Fatal(h)
	}
	r.next("personal", 30*time.Second)
	if h := r.b.Health("personal"); h != control.ContactsOK {
		t.Fatal(h)
	}
	path := filepath.Join(r.root, "personal", indexFile)
	before, _ := os.ReadFile(path)
	r.f.SetConnections("me@example.com", googletest.Contact("Ben Example", "ben@example.com"))

	for _, tc := range []struct {
		op   google.Op
		code google.Code
		want string
	}{
		{google.OpOtherContacts, google.CodeUnavailable, control.ContactsFailing},
		// (Not a dropped connection: net/http retries a GET on a reused
		// one that closed before answering.)
		{google.OpConnections, google.CodeQuota, control.ContactsFailing},
		{google.OpConnections, google.CodeTooMany, control.ContactsTooMany},
		{google.OpOtherContacts, google.CodeAPIDisabled, control.ContactsAPIDisabled},
		{google.OpRefresh, google.CodeInvalidGrant, control.ContactsConsent},
		{google.OpRefresh, google.CodeIdentity, control.ContactsIdentity},
	} {
		r.f.FailCode(tc.op, tc.code, 1)
		r.next("personal", Every+time.Hour) // past any token's life: each pass refreshes
		if h := r.b.Health("personal"); h != tc.want {
			t.Fatalf("%s %s: health %s", tc.op, tc.code, h)
		}
		if _, ok := r.b.Lookup("personal", "ada@example.com"); !ok {
			t.Fatalf("%s %s: the old index went", tc.op, tc.code)
		}
		if _, ok := r.b.Lookup("personal", "ben@example.com"); ok {
			t.Fatalf("%s %s: half a pass", tc.op, tc.code)
		}
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Fatalf("%s %s: index.json rewritten", tc.op, tc.code)
		}
		if !strings.Contains(r.logged(), string(tc.code)) {
			t.Fatalf("%s %s not logged: %s", tc.op, tc.code, r.logged())
		}
	}
	r.next("personal", Every)
	if h := r.b.Health("personal"); h != control.ContactsOK {
		t.Fatal(h)
	}
	if _, ok := r.b.Lookup("personal", "ben@example.com"); !ok {
		t.Fatal("the new list wasn't committed")
	}
	if logs := r.logged(); strings.Contains(logs, "example.com") || strings.Contains(logs, "Google's words") {
		t.Fatalf("logged %q", logs)
	}
}

// A pass that changes an account's health tells OnChange, once, with no
// lock held (the callback reads Health); one that doesn't, doesn't.
func TestHealthTold(t *testing.T) {
	r := newRig(t)
	var told []string
	r.b.o.OnChange = func(a string) { told = append(told, a+" "+r.b.Health(a)) }
	c := r.grant("me@example.com")
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	r.next("personal", Every)
	r.f.FailCode(google.OpConnections, google.CodeTooMany, 1)
	r.next("personal", Every)
	if got := strings.Join(told, ","); got != "personal ok,personal too-many" {
		t.Fatalf("told %q", got)
	}
}

// A transient failure is retried sooner than Every.
func TestRetrySooner(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.FailCode(google.OpConnections, google.CodeUnavailable, 1)
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	if h := r.b.Health("personal"); h != control.ContactsFailing {
		t.Fatal(h)
	}
	r.next("personal", retryLo)
	if h := r.b.Health("personal"); h != control.ContactsOK {
		t.Fatal(h)
	}
}

// holdFetches holds r.b's photo downloads and counts the most running at
// once. release lets them go once asking have come for a place and every
// goroutine of a pass is blocked, in a download or short of one: one let
// past the limit has been counted by then. asking is every fetcher there
// is, PhotoFetches a worker, and with each worker's own goroutine they are
// the least that can be blocked.
func (r *rig) holdFetches(asking int32) (most *atomic.Int32, release func()) {
	most = new(atomic.Int32)
	var asked, now atomic.Int32
	full := make(chan struct{})
	r.b.placing = func() { asked.Add(1) }
	fetch := r.b.fetch
	r.b.fetch = func(ctx context.Context, u string) ([]byte, error) {
		n := now.Add(1)
		defer now.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		select {
		case <-full:
		case <-ctx.Done():
		}
		return fetch(ctx, u)
	}
	return most, func() {
		r.t.Helper()
		waitFor(r.t, "every download held or waiting for a place", func() bool {
			if asked.Load() < asking {
				return false
			}
			states := workerStates()
			if len(states) < int(asking)+int(asking)/PhotoFetches {
				return false
			}
			for _, state := range states {
				if !strings.HasPrefix(state, "select") && !strings.HasPrefix(state, "chan receive") && !strings.HasPrefix(state, "sync.WaitGroup.Wait") {
					return false
				}
			}
			return true
		})
		close(full)
	}
}

// workerStates are the states, as a stack dump names them, of the
// goroutines running a worker's code or started by it. The dump stops
// them all, so it is one moment.
func workerStates() []string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	var states []string
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		head, stack, _ := strings.Cut(g, "\n")
		if _, state, ok := strings.Cut(head, "["); ok && strings.Contains(stack, "/internal/contacts.(*worker).") {
			states = append(states, state)
		}
	}
	return states
}

// Photos: at most 4 at once.
func TestPhotoConcurrency(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	var people []google.Person
	for i := range 20 {
		people = append(people, r.person("P", fmt.Sprintf("p%d@example.com", i), fmt.Sprintf("/p%d", i), googletest.JPEGPhoto(8, 8)))
	}
	r.f.SetConnections("me@example.com", people...)
	most, release := r.holdFetches(PhotoFetches)
	r.apply(r.b, map[string]state.Contact{"personal": c})
	release()
	r.waitPass("personal")
	if m := most.Load(); m != 4 {
		t.Fatalf("%d at once", m)
	}
	if r.f.Calls(google.OpPhoto) != 20 {
		t.Fatal(r.f.Calls(google.OpPhoto))
	}
}

// Photos: 500 a pass, the rest the next; one older than 30 days is
// fetched again; a 404 or 410 drops it; any other failure leaves it
// photo-less, tried next pass; a URL off the host list is counted by its
// label and never fetched.
func TestPhotoBounds(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	var people []google.Person
	for i := range 500 + 10 {
		people = append(people, r.person("P", fmt.Sprintf("p%d@example.com", i), fmt.Sprintf("/p%d", i), googletest.JPEGPhoto(8, 8)))
	}
	gone := r.person("Gone", "gone@example.com", "/gone", googletest.PhotoAnswer{Status: 410})
	broken := r.person("Broken", "broken@example.com", "/broken", googletest.PhotoAnswer{Status: 500})
	elsewhere := googletest.Contact("Elsewhere", "elsewhere@example.com")
	elsewhere.Photos = []google.Photo{{URL: "https://lh5.googleusercontent.com/secret-path", Meta: google.Meta{Primary: true, Source: google.SourceProfile}}}
	other := googletest.Contact("Other", "other@example.com")
	other.Photos = []google.Photo{{URL: "https://photos.example.com/secret-path", Meta: google.Meta{Primary: true, Source: google.SourceProfile}}}
	r.f.SetConnections("me@example.com", append([]google.Person{gone, broken, elsewhere, other}, people...)...)

	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	if n := r.f.Calls(google.OpPhoto); n != 500 {
		t.Fatalf("%d fetched in a pass", n)
	}
	logs := r.logged()
	if !strings.Contains(logs, "lh5.googleusercontent.com=1") || !strings.Contains(logs, google.PhotoOther+"=1") || strings.Contains(logs, "secret-path") {
		t.Fatalf("logs %q", logs)
	}
	for _, req := range r.f.Requests() {
		if strings.Contains(req.Path, "secret-path") {
			t.Fatal("fetched a URL off the list")
		}
	}
	r.next("personal", Every)
	// Twelve left, and broken again; gone isn't asked again within
	// PhotoAge.
	if n := r.f.Calls(google.OpPhoto); n != 500+13 {
		t.Fatalf("%d fetched after two passes", n)
	}
	for _, a := range []string{"gone@example.com", "broken@example.com", "elsewhere@example.com"} {
		if p, ok := r.b.Lookup("personal", a); !ok || p.Photo != "" {
			t.Fatalf("%s: %+v", a, p)
		}
	}
	p0, _ := r.b.Lookup("personal", "p0@example.com")
	if p0.Photo == "" {
		t.Fatal("no photo")
	}
	if p, _ := r.b.Lookup("personal", fmt.Sprintf("p%d@example.com", 500+9)); p.Photo != p0.Photo {
		t.Fatal("the rest weren't fetched on the next pass")
	}
	// Within PhotoAge, only the broken one again.
	r.next("personal", Every)
	if n := r.f.Calls(google.OpPhoto); n != 500+14 {
		t.Fatalf("%d", n)
	}
	// Past it, every one again (gone too), MaxPhotos at a time; p0 now
	// answers 410 and loses its photo, its file deleted.
	r.f.SetPhoto(google.PhotoHosts()[0], "/p0", googletest.PhotoAnswer{Status: 404})
	r.next("personal", 30*24*time.Hour)
	if n := r.f.Calls(google.OpPhoto); n != 2*500+14 {
		t.Fatalf("%d", n)
	}
	r.next("personal", Every)
	if p, _ := r.b.Lookup("personal", "p0@example.com"); p.Photo != "" {
		t.Fatal("a gone photo kept")
	}
	// Every other entry shares p0's bytes, so its file stays.
	if !isPhoto(r.root, "personal", p0.Photo) {
		t.Fatal("a file still named was deleted")
	}
}

// The cache stops at its cap: new photos wait, the health is full, and
// it's ok again once there's room.
func TestCacheFull(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	var people []google.Person
	var sizes []int64
	for i := range 6 {
		p := r.person("P", fmt.Sprintf("p%d@example.com", i), fmt.Sprintf("/p%d", i), googletest.JPEGPhoto(20+i*10, 20+i*10))
		people = append(people, p)
		b, err := r.f.API().Photo(context.Background(), p.Photos[0].URL)
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, int64(len(b)))
	}
	r.f.SetConnections("me@example.com", people...)
	// Room for the three smallest (and so for any one), never all six.
	r.b.maxCache = sizes[0] + sizes[1] + sizes[2]
	if sizes[5] > r.b.maxCache {
		t.Fatal(sizes)
	}
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	if h := r.b.Health("personal"); h != control.ContactsFull {
		t.Fatal(h)
	}
	files, _, err := photoFiles(filepath.Join(r.root, "personal", photosDir))
	if err != nil {
		t.Fatal(err)
	}
	var size int64
	for _, n := range files {
		size += n
	}
	if size > r.b.maxCache || len(files) == 0 || len(files) == 6 {
		t.Fatalf("%d files, %d bytes", len(files), size)
	}
	if !strings.Contains(r.logged(), "full") {
		t.Fatal(r.logged())
	}
	r.b.mu.Lock()
	r.b.maxCache = MaxCache
	r.b.mu.Unlock()
	r.next("personal", Every)
	if h := r.b.Health("personal"); h != control.ContactsOK {
		t.Fatal(h)
	}
	for i := range 6 {
		if p, _ := r.b.Lookup("personal", fmt.Sprintf("p%d@example.com", i)); p.Photo == "" {
			t.Fatalf("p%d waited past the cap's end", i)
		}
	}
}

// A pass deletes photo files no entry names: a removed contact's, a
// planted one, a temp file a crash left.
func TestOrphans(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	ada := r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30))
	ben := r.person("Ben", "ben@example.com", "/ben", googletest.JPEGPhoto(40, 40))
	r.f.SetConnections("me@example.com", ada, ben)
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	a, _ := r.b.Lookup("personal", "ada@example.com")
	b, _ := r.b.Lookup("personal", "ben@example.com")
	if a.Photo == "" || b.Photo == "" || a.Photo == b.Photo {
		t.Fatal(a, b)
	}
	photos := filepath.Join(r.root, "personal", photosDir)
	planted := strings.Repeat("c", 64) + ".jpg"
	for _, n := range []string{planted, ".x.jpg-123"} {
		if err := os.WriteFile(filepath.Join(photos, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.f.SetConnections("me@example.com", ada)
	r.next("personal", Every)
	des, _ := os.ReadDir(photos)
	if len(des) != 1 || des[0].Name() != a.Photo+".jpg" {
		t.Fatalf("%v", des)
	}
	if r.b.Named("personal", b.Photo) {
		t.Fatal("a removed contact's photo still named")
	}
}

// The daemon owns the cache: an account turned off loses its cache and
// its index, at once; anything else in the root goes at the first apply.
func TestOffDeletesCache(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(filepath.Join(r.root, "stale", photosDir), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(r.root, 0o700)
	me, work := r.grant("me@example.com"), r.grant("work@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	r.f.SetConnections("work@example.com", googletest.Contact("Ben", "ben@example.com"))
	r.apply(r.b, map[string]state.Contact{"personal": me, "work": work})
	if _, err := os.Lstat(filepath.Join(r.root, "stale")); !os.IsNotExist(err) {
		t.Fatal("an account that isn't on kept its cache")
	}
	r.waitPass("personal")
	r.waitPass("work")
	a, _ := r.b.Lookup("personal", "ada@example.com")
	r.apply(r.b, map[string]state.Contact{"work": work})
	if _, err := os.Lstat(filepath.Join(r.root, "personal")); !os.IsNotExist(err) {
		t.Fatal("cache kept")
	}
	if _, ok := r.b.Lookup("personal", "ada@example.com"); ok || r.b.Named("personal", a.Photo) || r.b.Health("personal") != control.ContactsOff {
		t.Fatal("index kept")
	}
	if _, ok := r.b.Lookup("work", "ben@example.com"); !ok || r.b.Health("work") != control.ContactsOK {
		t.Fatal("the other account lost its index")
	}
	r.apply(r.b, nil)
	if des, _ := os.ReadDir(r.root); len(des) != 0 {
		t.Fatalf("%v", des)
	}
}

// At start, an index on disk is loaded only if it records the grant's
// address and sub; otherwise the account's cache is deleted.
func TestStartChecksIdentity(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	r.b.Stop()

	// The same grant: loaded before any pass.
	b2 := r.book(time.Hour)
	r.apply(b2, map[string]state.Contact{"personal": c})
	if p, ok := b2.Lookup("personal", "ada@example.com"); !ok || p.Photo == "" || b2.Health("personal") != control.ContactsStarting {
		t.Fatalf("%+v %v", p, ok)
	}
	b2.Stop()

	// Another sub (and a refresh): deleted, nothing loaded.
	other := c
	other.Sub, other.Refresh = "1000000000000000099999", "1//other"
	b3 := r.book(time.Hour)
	r.apply(b3, map[string]state.Contact{"personal": other})
	if _, ok := b3.Lookup("personal", "ada@example.com"); ok {
		t.Fatal("another grant's index loaded")
	}
	if _, err := os.Lstat(filepath.Join(r.root, "personal")); !os.IsNotExist(err) {
		t.Fatal("another grant's cache kept")
	}
	b3.Stop()

	// Another address, the same sub: deleted, nothing loaded.
	b4 := r.book(0)
	r.apply(b4, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	b4.Stop()
	moved := c
	moved.Address = "me2@example.com"
	b5 := r.book(time.Hour)
	r.apply(b5, map[string]state.Contact{"personal": moved})
	if _, ok := b5.Lookup("personal", "ada@example.com"); ok {
		t.Fatal("another address's index loaded")
	}
	if _, err := os.Lstat(filepath.Join(r.root, "personal")); !os.IsNotExist(err) {
		t.Fatal("another address's cache kept")
	}
}

// A reload that changes only the refresh token keeps the index in memory
// for the new worker; one that changes the address doesn't.
func TestReloadKeepsIndexForSameIdentity(t *testing.T) {
	r := newRig(t)
	r.b = r.book(time.Hour)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", googletest.Contact("Ada", "ada@example.com"))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.next("personal", time.Hour)
	again := r.grant2(c)
	r.apply(r.b, map[string]state.Contact{"personal": again})
	if _, ok := r.b.Lookup("personal", "ada@example.com"); !ok || r.b.Health("personal") != control.ContactsStarting {
		t.Fatal("index dropped for a new refresh token")
	}
	moved := again
	moved.Address = "me2@example.com"
	r.apply(r.b, map[string]state.Contact{"personal": moved})
	if _, ok := r.b.Lookup("personal", "ada@example.com"); ok {
		t.Fatal("index kept for another address")
	}
}

// grant2 is a second contacts grant for c's user.
func (r *rig) grant2(c state.Contact) state.Contact {
	r.t.Helper()
	cs, _ := google.NewConsent(r.f.Credentials(), google.Contacts, c.Address)
	raw, _ := r.f.Approve(cs.URL(), c.Address)
	q, _ := remote.ParseCallback(raw)
	code, _ := cs.Callback(q)
	tok, err := r.f.API().Exchange(context.Background(), cs, code)
	if err != nil || tok.Identity.Sub != c.Sub {
		r.t.Fatal(err)
	}
	c.Refresh = tok.Refresh
	return c
}

// Apply cancels and joins a removed account's worker before it returns:
// no pass is running after it, whether the worker was listing or
// fetching photos, and nothing is written after.
//
// In a bubble with the fake's own server, whose real sockets stop the
// bubble's clock while it is up: so neither a call's own timeout nor any
// wait of the worker's can end it, only its cancel, and however busy the
// machine, JoinWait doesn't run out on it.
func TestApplyJoins(t *testing.T) {
	for _, op := range []google.Op{google.OpConnections, google.OpPhoto} {
		t.Run(string(op), func(t *testing.T) {
			testmem.Bubble(t, func(t *testing.T) {
				r := newRig(t)
				r.b.joinWait = JoinWait
				c := r.grant("me@example.com")
				r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
				r.f.Fail(op, googletest.Failure{Stall: true, Times: -1})
				r.apply(r.b, map[string]state.Contact{"personal": c})
				for r.f.Calls(op) == 0 {
					pause()
				}
				w := r.worker("personal")
				gone := func(when string) {
					t.Helper()
					if n := r.inPass.Load(); n != 0 {
						t.Fatalf("%d passes running %s", n, when)
					}
					if _, err := os.Lstat(filepath.Join(r.root, "personal")); !os.IsNotExist(err) {
						t.Fatalf("cache there %s", when)
					}
				}
				r.apply(r.b, nil)
				select {
				case <-w.done:
				default:
					t.Fatal("the worker outlived Apply")
				}
				gone("after Apply")
				if r.b.Health("personal") != control.ContactsOff {
					t.Fatal("health")
				}
				// Nor does anything it left behind write later: with the
				// sockets closed the clock runs, once all there is waits.
				r.f.Close()
				time.Sleep(time.Hour)
				gone("an hour after Apply")
			})
		})
	}
}

// A symlink in the cache is never followed: an account directory that is
// one is deleted as a link, its target untouched, and a root that is one
// is refused whole.
func TestSymlinks(t *testing.T) {
	r := newRig(t)
	target := t.TempDir()
	os.WriteFile(filepath.Join(target, "keep"), []byte("x"), 0o600)
	if err := os.MkdirAll(r.root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(r.root, "personal")); err != nil {
		t.Fatal(err)
	}
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", googletest.Contact("Ada", "ada@example.com"))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	if _, err := os.Stat(filepath.Join(target, "keep")); err != nil {
		t.Fatal("the link's target was touched")
	}
	if m := mode(t, filepath.Join(r.root, "personal")); !m.IsDir() {
		t.Fatal("still a link")
	}
	r.b.Stop()

	// The root a link: nothing is written through it, nothing deleted.
	r2 := newRig(t)
	os.MkdirAll(filepath.Dir(r2.root), 0o700)
	if err := os.Symlink(target, r2.root); err != nil {
		t.Fatal(err)
	}
	c2 := r2.grant("me@example.com")
	r2.f.SetConnections("me@example.com", googletest.Contact("Ada", "ada@example.com"))
	if err := r2.tryApply(r2.b, map[string]state.Contact{"personal": c2}); !errors.Is(err, ErrPending) {
		t.Fatal(err)
	}
	if h := r2.b.Health("personal"); h != control.ContactsFailing {
		t.Fatal(h)
	}
	des, _ := os.ReadDir(target)
	if len(des) != 1 || des[0].Name() != "keep" {
		t.Fatalf("%v", des)
	}
}

// CacheRoot is under $XDG_CACHE_HOME, else ~/.cache.
func TestCacheRoot(t *testing.T) {
	d := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", d)
	if got, err := CacheRoot(); err != nil || got != filepath.Join(d, "pneu", "contacts") {
		t.Fatal(got, err)
	}
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("HOME", d)
	if got, err := CacheRoot(); err != nil || got != filepath.Join(d, ".cache", "pneu", "contacts") {
		t.Fatal(got, err)
	}
}

// Apply refuses a generation with accounts on when there's no cache
// directory, and anything after Stop. With no cache directory, turning
// every account off is ok only for a book no generation has named an
// account to: else a cache it can't see may be there, and it's pending.
func TestApplyRefuses(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	snap := state.ContactsSnapshot{Contacts: state.Contacts{Generation: 1, Client: r.f.ClientID,
		Accounts: map[string]state.Contact{"personal": c}}}
	if err := NewBook(BookOptions{API: r.f.API()}).Apply(state.ContactsSnapshot{}, google.Credentials{}); err != nil {
		t.Fatalf("nothing to delete: %v", err)
	}
	b := NewBook(BookOptions{API: r.f.API()})
	if err := b.Apply(snap, r.f.Credentials()); err == nil || errors.Is(err, ErrPending) {
		t.Fatalf("applied with no cache directory: %v", err)
	}
	for range 2 {
		if err := b.Apply(state.ContactsSnapshot{}, google.Credentials{}); !errors.Is(err, ErrPending) {
			t.Fatalf("off with no cache directory to delete from: %v", err)
		}
	}
	r.b.Stop()
	if err := r.b.Apply(snap, r.f.Credentials()); err == nil {
		t.Fatal("applied after Stop")
	}
}

// The holder answers contacts-state from the book.
func TestHolderHealth(t *testing.T) {
	x := newFixture(t)
	health := control.ContactsOK
	x.h.o.Health = func(string) string { return health }
	x.initPush(client)
	x.set(client, "personal")
	x.h.Start()
	if st := x.h.State("personal"); st.State != control.ContactsOK {
		t.Fatal(st)
	}
	if st := x.h.State("work"); st.State != control.ContactsOff {
		t.Fatal(st)
	}
	health = control.ContactsOff // the book hasn't caught up
	if st := x.h.State("personal"); st.State != control.ContactsStarting {
		t.Fatal(st)
	}
}

// A contacts.json the holder refuses fails closed through the book: the
// workers are cancelled and joined, every account's cache and index
// deleted, as for an account turned off, and every account is failing
// until the file is usable again. A refused file at start deletes what a
// previous run left.
func TestRefusedDeletesCache(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	store, setClient, cur := contactsStore(r, c)
	holder := func(b *Book) *Holder {
		return New(Options{Store: store, Apply: b.Apply, Health: b.Health, Logf: func(string, ...any) {}})
	}
	cache := filepath.Join(r.root, "personal")

	h := holder(r.b)
	h.Start()
	r.waitPass("personal")
	if st := h.State("personal"); st.State != control.ContactsOK {
		t.Fatalf("start: %+v", st)
	}

	setClient("999-other.apps.googleusercontent.com")
	if got, err := h.Reload(cur.Generation, cur.Hash); err != nil || got != control.ReloadMismatch {
		t.Fatalf("refused: %v %v", got, err)
	}
	if n := r.inPass.Load(); n != 0 {
		t.Fatalf("%d passes running after the refusal", n)
	}
	if _, err := os.Lstat(cache); !os.IsNotExist(err) {
		t.Fatal("a refused file kept the cache")
	}
	if _, ok := r.b.Lookup("personal", "ada@example.com"); ok {
		t.Fatal("a refused file kept the index")
	}
	for _, name := range []string{"personal", "work"} {
		if st := h.State(name); st.State != control.ContactsFailing {
			t.Fatalf("%s while refused: %+v", name, st)
		}
	}

	setClient(r.f.ClientID)
	if got, err := h.Reload(cur.Generation, cur.Hash); err != nil || got != control.ReloadApplied {
		t.Fatalf("usable again: %v %v", got, err)
	}
	r.waitPass("personal")
	if st := h.State("personal"); st.State != control.ContactsOK {
		t.Fatalf("usable again: %+v", st)
	}
	if _, err := os.Lstat(cache); err != nil {
		t.Fatal("no cache after the pass")
	}

	// The next run starts on a refused file.
	r.b.Stop()
	setClient("999-other.apps.googleusercontent.com")
	b2 := r.book(0)
	h2 := holder(b2)
	h2.Start()
	if _, err := os.Lstat(cache); !os.IsNotExist(err) {
		t.Fatal("a refused file at start kept the cache")
	}
	if st := h2.State("personal"); st.State != control.ContactsFailing {
		t.Fatalf("refused at start: %+v", st)
	}
}

// --- the review's rulings ---------------------------------------------------

// pause is a millisecond of the real clock, in a bubble too.
func pause() {
	ts := syscall.NsecToTimespec(int64(time.Millisecond))
	syscall.Nanosleep(&ts, nil)
}

// waitFor polls cond for up to ten seconds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("never: " + what)
		}
		time.Sleep(time.Millisecond)
	}
}

// worker is account's current worker, nil for none.
func (r *rig) worker(account string) *worker {
	r.b.mu.RLock()
	defer r.b.mu.RUnlock()
	if a := r.b.accounts[account]; a != nil {
		return a.worker
	}
	return nil
}

// A pass's 20,000 people are both lists' together, people with no
// address counted: 10,000 and 10,000 pass; one more is too-many, and the
// old index stays.
func TestBudgetAcrossLists(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	nobody := func(n int) []google.Person {
		ps := make([]google.Person, n)
		for i := range ps {
			ps[i] = google.Person{Names: []google.Name{{Display: "N", Meta: google.Meta{Primary: true, Source: google.SourceContact}}}}
		}
		return ps
	}
	r.f.SetConnections("me@example.com", append(nobody(9999), googletest.Contact("Ada", "ada@example.com"))...)
	r.f.SetOtherContacts("me@example.com", nobody(10000)...)
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	if h := r.b.Health("personal"); h != control.ContactsOK {
		t.Fatalf("20,000 in all: %s", h)
	}
	r.f.SetConnections("me@example.com", append(nobody(9999), googletest.Contact("Ben", "ben@example.com"))...)
	r.f.SetOtherContacts("me@example.com", nobody(10001)...)
	r.next("personal", 6*time.Hour)
	if h := r.b.Health("personal"); h != control.ContactsTooMany {
		t.Fatalf("20,001 in all: %s", h)
	}
	if _, ok := r.b.Lookup("personal", "ada@example.com"); !ok {
		t.Fatal("the old index went")
	}
	if _, ok := r.b.Lookup("personal", "ben@example.com"); ok {
		t.Fatal("a pass past the bound committed")
	}
}

// The list is committed, in memory and on disk, while the pass's photos
// are still downloading.
func TestListCommittedBeforePhotos(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	r.f.Fail(google.OpPhoto, googletest.Failure{Stall: true, Times: -1})
	r.apply(r.b, map[string]state.Contact{"personal": c})
	waitFor(t, "a photo asked for", func() bool { return r.f.Calls(google.OpPhoto) > 0 })
	if p, ok := r.b.Lookup("personal", "ada@example.com"); !ok || p.Name != "Ada" || p.Photo != "" {
		t.Fatalf("in memory: %+v %v", p, ok)
	}
	raw, err := os.ReadFile(filepath.Join(r.root, "personal", indexFile))
	if err != nil {
		t.Fatal(err)
	}
	if idx, err := parseIndex(raw); err != nil || idx.Entries["ada@example.com"].Name != "Ada" {
		t.Fatalf("on disk: %v", err)
	}
}

// The spec's bounds, as numbers: 64 MiB a cache, 4 downloads at once, 2
// seconds for cancelled workers, inside the reload's own deadline.
func TestSpecBounds(t *testing.T) {
	b := NewBook(BookOptions{})
	if b.maxCache != 64<<20 || cap(b.slots) != 4 {
		t.Fatal(b.maxCache, cap(b.slots))
	}
	// The other tests' books wait longer for a worker than a real one does.
	if b.joinWait != 2*time.Second || b.joinWait >= control.ReloadTimeout {
		t.Fatalf("a reload waits %v for its workers, and its caller %v for it", b.joinWait, control.ReloadTimeout)
	}
}

// At most 4 photos download at once across every account, not 4 each.
func TestPhotoConcurrencyAcrossAccounts(t *testing.T) {
	r := newRig(t)
	grants := map[string]state.Contact{}
	for _, a := range []string{"personal", "work"} {
		email := a + "@example.com"
		grants[a] = r.grant(email)
		var people []google.Person
		for i := range 20 {
			people = append(people, r.person("P", fmt.Sprintf("p%d@example.com", i), fmt.Sprintf("/%s%d", a, i), googletest.JPEGPhoto(8, 8+i)))
		}
		r.f.SetConnections(email, people...)
	}
	most, release := r.holdFetches(2 * PhotoFetches)
	r.apply(r.b, grants)
	release()
	r.waitPass("personal")
	r.waitPass("work")
	if m := most.Load(); m != 4 {
		t.Fatalf("%d at once", m)
	}
}

// contactsStore is a push directory with client.json and state.json for
// r's fake client and a contacts.json with c on as personal; setClient
// rewrites both for another client id.
func contactsStore(r *rig, c state.Contact) (state.Store, func(id string), state.ContactsSnapshot) {
	t := r.t
	store := state.Store{Dir: state.Dir(filepath.Join(t.TempDir(), "pneu"))}
	setClient := func(id string) {
		t.Helper()
		l, err := store.Lock(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer l.Unlock()
		if _, err := l.WriteClient(clientJSON(id, r.f.Secret)); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Update(func(f *state.File) error {
			f.Project, f.Install, f.Client = "pneu-push-123", "0123456789abcdef", id
			f.Owner = state.Owner{Sub: "1", Email: "owner@example.com", Refresh: "1//o", Granted: granted}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	setClient(r.f.ClientID)
	l, err := store.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Unlock()
	cur, err := l.UpdateContacts(r.f.ClientID, func(cs *state.Contacts) error { cs.Accounts["personal"] = c; return nil })
	if err != nil {
		t.Fatal(err)
	}
	return store, setClient, cur
}

// A client.json that is missing, damaged (a secret where a key was, which
// a parser would have named) or another client's fails closed as a
// refused contacts.json does: every worker joined, every cache deleted,
// every account failing, in fixed words.
func TestClientRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(store state.Store)
	}{
		{"missing", func(store state.Store) {
			os.Remove(filepath.Join(store.Dir, state.ClientFile))
		}},
		{"damaged", func(store state.Store) {
			os.WriteFile(filepath.Join(store.Dir, state.ClientFile), []byte(`{"installed":{"GOCSPX-SECRETTOKEN":1,"GOCSPX-SECRETTOKEN":2}}`), 0o600)
		}},
		{"another client", func(store state.Store) {
			l, _ := store.Lock(context.Background())
			defer l.Unlock()
			l.WriteClient(clientJSON("999-other.apps.googleusercontent.com", "GOCSPX-other"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			c := r.grant("me@example.com")
			r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
			store, _, cur := contactsStore(r, c)
			var logs []string
			var mu sync.Mutex
			h := New(Options{Store: store, Apply: r.b.Apply, Health: r.b.Health, Logf: func(f string, a ...any) {
				mu.Lock()
				defer mu.Unlock()
				logs = append(logs, fmt.Sprintf(f, a...))
			}})
			h.Start()
			r.waitPass("personal")
			if st := h.State("personal"); st.State != control.ContactsOK {
				t.Fatalf("start: %+v", st)
			}
			tc.spoil(store)
			if got, err := h.Reload(cur.Generation, cur.Hash); err != nil || got != control.ReloadMismatch {
				t.Fatalf("refused: %v %v", got, err)
			}
			if n := r.inPass.Load(); n != 0 || r.worker("personal") != nil {
				t.Fatalf("%d passes running after the refusal", n)
			}
			if _, err := os.Lstat(filepath.Join(r.root, "personal")); !os.IsNotExist(err) {
				t.Fatal("cache kept")
			}
			if _, ok := r.b.Lookup("personal", "ada@example.com"); ok {
				t.Fatal("index kept")
			}
			if st := h.State("personal"); st.State != control.ContactsFailing {
				t.Fatalf("%+v", st)
			}
			mu.Lock()
			all := strings.Join(logs, "\n")
			mu.Unlock()
			if strings.Contains(all, "SECRETTOKEN") || !strings.Contains(all, state.ClientFile) {
				t.Fatalf("logs %q", all)
			}
		})
	}
}

// A worker that hasn't finished within JoinWait leaves Apply pending,
// never ok: its account's cache isn't deleted under it, a changed
// account gets no second worker beside it, repeated applies wait on no
// extra goroutine, and the next apply once it has finished completes it.
func TestApplyPendingUntilJoined(t *testing.T) {
	r := newRig(t)
	r.b.joinWait = time.Millisecond
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	// Released before Stop's cleanup runs: a failed assertion can't hang it.
	t.Cleanup(free)
	r.b.beforePass = func(string) { r.inPass.Add(1); <-release } // deaf to its context
	r.waitWaiting()
	r.f.Clock.Advance(Every)
	waitFor(t, "a pass held", func() bool { return r.inPass.Load() == 1 })
	stuck := r.worker("personal")

	// A changed grant: pending, and no second worker.
	again := r.grant2(c)
	if err := r.tryApply(r.b, map[string]state.Contact{"personal": again}); !errors.Is(err, ErrPending) {
		t.Fatalf("a changed grant beside a running worker: %v", err)
	}
	if w := r.worker("personal"); w != nil {
		t.Fatal("a second worker beside the first")
	}
	// Off: pending, its cache kept while the worker may write it.
	if err := r.tryApply(r.b, nil); !errors.Is(err, ErrPending) {
		t.Fatalf("off beside a running worker: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, "personal")); err != nil {
		t.Fatal("deleted under a running worker")
	}
	if _, ok := r.b.Lookup("personal", "ada@example.com"); ok || r.b.Health("personal") != control.ContactsOff {
		t.Fatal("an account off still served")
	}
	g := runtime.NumGoroutine()
	for range 5 {
		if err := r.tryApply(r.b, nil); !errors.Is(err, ErrPending) {
			t.Fatal(err)
		}
	}
	if n := runtime.NumGoroutine(); n > g+2 {
		t.Fatalf("%d goroutines, %d before five applies", n, g)
	}
	free()
	<-stuck.done
	if err := r.tryApply(r.b, nil); err != nil {
		t.Fatalf("once finished: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, "personal")); !os.IsNotExist(err) {
		t.Fatal("cache kept once the worker finished")
	}

	// A changed grant once the old worker is joined: a new worker.
	r.b.beforePass = func(string) { r.inPass.Add(1) }
	r.apply(r.b, map[string]state.Contact{"personal": again})
	if w := r.worker("personal"); w == nil || w == stuck || w.c.Refresh != again.Refresh {
		t.Fatal("no new worker")
	}
}

// Apply joins the old worker of a changed grant before it returns, and
// for another address deletes the cache it left, whatever the worker was
// doing.
func TestApplyJoinsChanged(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	r.f.Fail(google.OpConnections, googletest.Failure{Stall: true, Times: -1})
	r.waitWaiting()
	r.f.Clock.Advance(Every)
	waitFor(t, "a list stalled", func() bool { return r.f.Calls(google.OpConnections) == 2 })
	old := r.worker("personal")
	again := r.grant2(c)
	r.apply(r.b, map[string]state.Contact{"personal": again})
	select {
	case <-old.done:
	default:
		t.Fatal("the old worker runs on after Apply")
	}
	if w := r.worker("personal"); w == nil || w == old || w.c.Refresh != again.Refresh {
		t.Fatal("no new worker on the new refresh token")
	}
	if _, ok := r.b.Lookup("personal", "ada@example.com"); !ok {
		t.Fatal("the same address and sub lost its index")
	}
	waitFor(t, "the new worker's list", func() bool { return r.f.Calls(google.OpConnections) == 3 })
	old = r.worker("personal")
	moved := again
	moved.Address = "me2@example.com"
	r.apply(r.b, map[string]state.Contact{"personal": moved})
	select {
	case <-old.done:
	default:
		t.Fatal("the old worker runs on after Apply")
	}
	if _, err := os.Lstat(filepath.Join(r.root, "personal")); !os.IsNotExist(err) {
		t.Fatal("another address's cache kept")
	}
	if _, ok := r.b.Lookup("personal", "ada@example.com"); ok {
		t.Fatal("another address's index served")
	}
}

// photos/ swapped for a symlink to a copy of itself: no photo is
// advertised or opened through it, and at start an index beside it isn't
// loaded; the cache goes, the link's target untouched.
func TestPhotosDirSymlink(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	ada, _ := r.b.Lookup("personal", "ada@example.com")
	if ada.Photo == "" {
		t.Fatal("no photo")
	}
	photos := filepath.Join(r.root, "personal", photosDir)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(photos, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, photos); err != nil {
		t.Fatal(err)
	}
	if p, _ := r.b.Lookup("personal", "ada@example.com"); p.Photo != "" {
		t.Fatal("a photo advertised through a symlinked directory")
	}
	if f, err := r.b.OpenPhoto("personal", ada.Photo); err != ErrNoPhoto {
		if f != nil {
			f.Close()
		}
		t.Fatal("a photo opened through a symlinked directory")
	}
	r.b.Stop()
	b2 := r.book(time.Hour)
	r.apply(b2, map[string]state.Contact{"personal": c})
	if _, ok := b2.Lookup("personal", "ada@example.com"); ok {
		t.Fatal("an index beside a symlinked photos/ loaded")
	}
	if _, err := os.Lstat(filepath.Join(r.root, "personal")); !os.IsNotExist(err) {
		t.Fatal("cache kept")
	}
	if _, err := os.Stat(filepath.Join(elsewhere, ada.Photo+".jpg")); err != nil {
		t.Fatal("the link's target was touched")
	}
}

// A photos/ that can't be used doesn't hold the list back: it's
// committed, and the health is failing.
func TestListWithoutPhotosDir(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	photos := filepath.Join(r.root, "personal", photosDir)
	if err := os.Chmod(photos, 0o755); err != nil {
		t.Fatal(err)
	}
	r.f.SetConnections("me@example.com", googletest.Contact("Ben", "ben@example.com"))
	r.next("personal", Every)
	if _, ok := r.b.Lookup("personal", "ben@example.com"); !ok {
		t.Fatal("the list waited on photos/")
	}
	raw, _ := os.ReadFile(filepath.Join(r.root, "personal", indexFile))
	if idx, err := parseIndex(raw); err != nil || len(idx.Entries) != 1 || idx.Entries["ben@example.com"].Name != "Ben" {
		t.Fatalf("index.json: %v", err)
	}
	if h := r.b.Health("personal"); h != control.ContactsFailing {
		t.Fatal(h)
	}
}

// photoSize is the cached size of a photo answer: what the boundary
// re-encodes it to.
func (r *rig) photoSize(path string) int64 {
	r.t.Helper()
	b, err := r.f.API().Photo(context.Background(), "https://"+google.PhotoHosts()[0]+path)
	if err != nil {
		r.t.Fatal(err)
	}
	return int64(len(b))
}

// A photo fetched again with new bytes replaces its old file within the
// cap: the file it replaces counts as freed.
func TestCacheFullReplacement(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	ada := r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(60, 60))
	r.f.SetConnections("me@example.com", ada)
	r.f.SetPhoto(google.PhotoHosts()[0], "/next", googletest.JPEGPhoto(50, 50))
	a, b := r.photoSize("/ada"), r.photoSize("/next")
	r.b.maxCache = max(a, b) + 1 // either, never both
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	first, _ := r.b.Lookup("personal", "ada@example.com")
	if first.Photo == "" {
		t.Fatal("no photo")
	}
	r.f.SetPhoto(google.PhotoHosts()[0], "/ada", googletest.JPEGPhoto(50, 50))
	r.next("personal", 30*24*time.Hour)
	if h := r.b.Health("personal"); h != control.ContactsOK {
		t.Fatalf("health %s: %s", h, r.logged())
	}
	if p, _ := r.b.Lookup("personal", "ada@example.com"); p.Photo == "" || p.Photo == first.Photo {
		t.Fatal("not replaced")
	}
	files, _, _ := photoFiles(filepath.Join(r.root, "personal", photosDir))
	if len(files) != 1 {
		t.Fatalf("%d files", len(files))
	}
}

// One photo that doesn't fit doesn't stop the rest of the pass.
func TestCacheFullSkipsOne(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	people := []google.Person{r.person("Big", "big@example.com", "/a-big", googletest.JPEGPhoto(400, 400))}
	var small int64
	for i := range 10 {
		path := fmt.Sprintf("/b%d", i)
		people = append(people, r.person("P", fmt.Sprintf("p%d@example.com", i), path, googletest.JPEGPhoto(8, 8+i)))
		small += r.photoSize(path)
	}
	r.b.maxCache = small + 1
	if r.photoSize("/a-big") <= r.b.maxCache {
		t.Fatal("the big photo fits")
	}
	r.f.SetConnections("me@example.com", people...)
	// The big one is turned away first: as many small ones as download at
	// once wait for each other, and the last of them has its place.
	var smalls atomic.Int32
	turned := make(chan struct{})
	fetch := r.b.fetch
	r.b.fetch = func(ctx context.Context, u string) ([]byte, error) {
		if !strings.Contains(u, "/a-big") {
			if smalls.Add(1) == PhotoFetches {
				close(turned)
			}
			select {
			case <-turned:
			case <-ctx.Done():
			}
		}
		return fetch(ctx, u)
	}
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	if h := r.b.Health("personal"); h != control.ContactsFull {
		t.Fatal(h)
	}
	for i := range 10 {
		if p, _ := r.b.Lookup("personal", fmt.Sprintf("p%d@example.com", i)); p.Photo == "" {
			t.Fatalf("p%d waited behind a photo that didn't fit", i)
		}
	}
}

// Photos that keep failing go to the back: 500 failing URLs can't keep
// the rest from their turn.
func TestFailingPhotosDontStarve(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	var people []google.Person
	for i := range 500 {
		people = append(people, r.person("F", fmt.Sprintf("f%d@example.com", i), fmt.Sprintf("/a%03d", i), googletest.PhotoAnswer{Status: 500}))
	}
	for i := range 3 {
		people = append(people, r.person("G", fmt.Sprintf("g%d@example.com", i), fmt.Sprintf("/z%d", i), googletest.JPEGPhoto(8, 8+i)))
	}
	r.f.SetConnections("me@example.com", people...)
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	r.next("personal", Every)
	for i := range 3 {
		if p, _ := r.b.Lookup("personal", fmt.Sprintf("g%d@example.com", i)); p.Photo == "" {
			t.Fatalf("g%d starved", i)
		}
	}
	if n := r.f.Calls(google.OpPhoto); n != 500+500 {
		t.Fatalf("%d fetched", n)
	}
}

// A gone photo (404, 410) isn't asked again within 30 days; a new URL
// for the same person is fetched at the next pass.
func TestGonePhotoNewURL(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/gone", googletest.PhotoAnswer{Status: 410}))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	r.next("personal", Every)
	if n := r.f.Calls(google.OpPhoto); n != 1 {
		t.Fatalf("a gone photo asked again: %d", n)
	}
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/new", googletest.JPEGPhoto(30, 30)))
	r.next("personal", Every)
	if p, _ := r.b.Lookup("personal", "ada@example.com"); p.Photo == "" {
		t.Fatal("a new URL waited")
	}
}

// A photo file OpenPhoto would refuse (another mode) isn't advertised,
// and the next pass deletes it and fetches it again.
func TestPhotoFileMode(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	ada, _ := r.b.Lookup("personal", "ada@example.com")
	path := filepath.Join(r.root, "personal", photosDir, ada.Photo+".jpg")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if p, _ := r.b.Lookup("personal", "ada@example.com"); p.Photo != "" {
		t.Fatal("a 0644 photo advertised")
	}
	r.next("personal", Every)
	if p, _ := r.b.Lookup("personal", "ada@example.com"); p.Photo != ada.Photo {
		t.Fatal("not fetched again")
	}
	if m := mode(t, path); m.Perm() != 0o600 {
		t.Fatal(m)
	}
}

// Once index.json is renamed into place it is the index, though the
// directory's fsync then fails; the log says so in fixed words, no path
// and no OS text.
func TestIndexDirSyncFails(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", googletest.Contact("Ada", "ada@example.com"))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	was := syncDir
	syncDir = func(*os.File) error { return syscall.EIO }
	t.Cleanup(func() { syncDir = was })
	r.f.SetConnections("me@example.com", googletest.Contact("Ben", "ben@example.com"))
	r.next("personal", Every)
	if _, ok := r.b.Lookup("personal", "ben@example.com"); !ok {
		t.Fatal("memory kept the old index")
	}
	if logs := r.logged(); !strings.Contains(logs, "fsync of a directory: "+kindIO) || strings.Contains(logs, syscall.EIO.Error()) || strings.Contains(logs, r.root) {
		t.Fatalf("logs %q", logs)
	}
}

// Temp files a crashed index write left go at start and at each pass.
func TestIndexTemps(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", googletest.Contact("Ada", "ada@example.com"))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	dir := filepath.Join(r.root, "personal")
	temp := filepath.Join(dir, "."+indexFile+"-123")
	os.WriteFile(temp, []byte("old contacts"), 0o600)
	r.next("personal", Every)
	if _, err := os.Lstat(temp); !os.IsNotExist(err) {
		t.Fatal("a pass left a temp file")
	}
	r.b.Stop()
	os.WriteFile(temp, []byte("old contacts"), 0o600)
	b2 := r.book(time.Hour)
	r.apply(b2, map[string]state.Contact{"personal": c})
	if _, ok := b2.Lookup("personal", "ada@example.com"); !ok {
		t.Fatal("index not loaded")
	}
	if _, err := os.Lstat(temp); !os.IsNotExist(err) {
		t.Fatal("start left a temp file")
	}
}

// --- the second review's rulings ---------------------------------------------

// unremovable makes root/name a cache that can't be deleted (a file in a
// directory without write permission) and returns what makes it
// removable again, also run at cleanup.
func unremovable(t *testing.T, root, name string) func() {
	t.Helper()
	locked := filepath.Join(root, name, photosDir)
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(root, 0o700)
	if err := os.WriteFile(filepath.Join(locked, "x.jpg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	fix := func() { os.Chmod(locked, 0o700) }
	t.Cleanup(fix)
	return fix
}

// noPathIn fails if s names anything of the filesystem: root, the
// entry's name, or the OS's words for the failure.
func noPathIn(t *testing.T, s, root, name string) {
	t.Helper()
	for _, bad := range []string{root, name, syscall.EACCES.Error(), "x.jpg"} {
		if strings.Contains(s, bad) {
			t.Fatalf("%q names %q", s, bad)
		}
	}
}

// The cache of an account that's off which can't be deleted leaves the
// apply pending, in fixed words, and the next apply deletes it: through
// the book, and through the holder, whose reload of the same generation
// tries again until it's done.
func TestOffDeletionPending(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root deletes anything")
	}
	r := newRig(t)
	fix := unremovable(t, r.root, "stale-account")
	err := r.tryApply(r.b, nil)
	if !errors.Is(err, ErrPending) || !strings.Contains(err.Error(), kindPermission) {
		t.Fatalf("an undeletable cache: %v", err)
	}
	noPathIn(t, err.Error(), r.root, "stale-account")
	if err := r.tryApply(r.b, nil); !errors.Is(err, ErrPending) {
		t.Fatalf("again: %v", err)
	}
	fix()
	if err := r.tryApply(r.b, nil); err != nil {
		t.Fatalf("once deletable: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, "stale-account")); !os.IsNotExist(err) {
		t.Fatal("cache kept")
	}

	// Through the holder: Start is partial, a reload of the same
	// generation is still pending, then done.
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", googletest.Contact("Ada", "ada@example.com"))
	store, _, cur := contactsStore(r, c)
	var mu sync.Mutex
	var logs []string
	h := New(Options{Store: store, Apply: r.b.Apply, Health: r.b.Health, Logf: func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(f, a...))
	}})
	fix = unremovable(t, r.root, "stale-account")
	h.Start()
	if _, err := h.Reload(cur.Generation, cur.Hash); !errors.Is(err, ErrPending) {
		t.Fatalf("reload while undeletable: %v", err)
	}
	fix()
	if got, err := h.Reload(cur.Generation, cur.Hash); err != nil || got != control.ReloadApplied {
		t.Fatalf("reload once deletable: %v %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, "stale-account")); !os.IsNotExist(err) {
		t.Fatal("cache kept")
	}
	mu.Lock()
	all := strings.Join(logs, "\n")
	mu.Unlock()
	if !strings.Contains(all, kindPermission) {
		t.Fatalf("logs %q", all)
	}
	noPathIn(t, all, r.root, "stale-account")
}

// The account directory swapped for a symlink while a photo downloads:
// immediately before the photo is written, every directory from the root
// down is checked again, and nothing is written through the link.
func TestPhotoWriteRechecksDirs(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	asked := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	fetch := r.b.fetch
	r.b.fetch = func(ctx context.Context, u string) ([]byte, error) {
		asked <- struct{}{}
		<-release
		return fetch(ctx, u)
	}
	r.apply(r.b, map[string]state.Contact{"personal": c})
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("no photo asked for")
	}
	account := filepath.Join(r.root, "personal")
	if err := os.Rename(account, filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(t.TempDir(), "planted")
	if err := os.MkdirAll(filepath.Join(planted, photosDir), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chmod(planted, 0o700)
	os.Chmod(filepath.Join(planted, photosDir), 0o700)
	if err := os.Symlink(planted, account); err != nil {
		t.Fatal(err)
	}
	free()
	r.waitPass("personal")
	if des, _ := os.ReadDir(filepath.Join(planted, photosDir)); len(des) != 0 {
		t.Fatalf("written through a symlink: %v", des)
	}
	if des, _ := os.ReadDir(planted); len(des) != 1 {
		t.Fatalf("written through a symlink: %v", des)
	}
	if h := r.b.Health("personal"); h != control.ContactsFailing {
		t.Fatal(h)
	}
	logs := r.logged()
	if !strings.Contains(logs, kindSymlink) || strings.Contains(logs, r.root) || strings.Contains(logs, planted) {
		t.Fatalf("logs %q", logs)
	}
}

// An index renamed into place is the index in memory too, though the
// worker that wrote it is cancelled (a new refresh token) before it
// publishes: disk and memory never disagree.
func TestRenamedIndexServed(t *testing.T) {
	r := newRig(t)
	r.b = r.book(time.Hour)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", googletest.Contact("Ada", "ada@example.com"))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.next("personal", time.Hour)
	held := make(chan struct{})
	var once atomic.Bool
	r.b.renamed = func(w *worker) {
		if once.CompareAndSwap(false, true) {
			close(held)
			<-w.ctx.Done()
		}
	}
	r.f.SetConnections("me@example.com", googletest.Contact("Ben", "ben@example.com"))
	r.waitWaiting()
	r.f.Clock.Advance(Every)
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatal("no index renamed")
	}
	r.apply(r.b, map[string]state.Contact{"personal": r.grant2(c)})
	raw, err := os.ReadFile(filepath.Join(r.root, "personal", indexFile))
	if err != nil {
		t.Fatal(err)
	}
	if idx, err := parseIndex(raw); err != nil || idx.Entries["ben@example.com"].Name != "Ben" {
		t.Fatalf("on disk: %v", err)
	}
	if _, ok := r.b.Lookup("personal", "ben@example.com"); !ok {
		t.Fatal("memory kept the index the disk replaced")
	}
}

// A pass deletes stale temp files when it starts, so one whose list
// fails deletes them too; one it can't delete is logged in fixed words.
func TestTempsSweptAtPassStart(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root deletes anything")
	}
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", googletest.Contact("Ada", "ada@example.com"))
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	dir := filepath.Join(r.root, "personal")
	temp := filepath.Join(dir, "."+indexFile+"-123")
	os.WriteFile(temp, []byte("old contacts"), 0o600)
	stuck := filepath.Join(dir, "."+indexFile+"-456", "locked")
	if err := os.MkdirAll(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(stuck, "x.jpg"), []byte("x"), 0o600)
	os.Chmod(stuck, 0o500)
	t.Cleanup(func() { os.Chmod(stuck, 0o700) })
	r.f.Fail(google.OpConnections, googletest.Failure{Status: 500, Times: -1})
	r.next("personal", Every)
	if h := r.b.Health("personal"); h != control.ContactsFailing {
		t.Fatal(h)
	}
	if _, err := os.Lstat(temp); !os.IsNotExist(err) {
		t.Fatal("a failed pass left a temp file")
	}
	logs := r.logged()
	if !strings.Contains(logs, "delete temp files") || !strings.Contains(logs, kindPermission) {
		t.Fatalf("logs %q", logs)
	}
	noPathIn(t, logs, r.root, "-456")
}

// A photo fetched 30 days ago less a minute isn't due; at 30 days it is.
func TestPhotoAgeBoundary(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada", "ada@example.com", "/ada", googletest.JPEGPhoto(30, 30)))
	on := map[string]state.Contact{"personal": c}
	r.apply(r.b, on)
	r.waitPass("personal")
	r.b.Stop()
	raw, err := os.ReadFile(filepath.Join(r.root, "personal", indexFile))
	if err != nil {
		t.Fatal(err)
	}
	idx, err := parseIndex(raw)
	if err != nil || len(idx.Photos) != 1 {
		t.Fatal(err)
	}
	var fetched time.Time
	for _, rec := range idx.Photos {
		fetched = rec.Fetched
	}
	for _, tc := range []struct {
		age   time.Duration
		calls int
	}{{PhotoAge - time.Minute, 1}, {PhotoAge, 2}} {
		r.f.Clock.Set(fetched.Add(tc.age))
		b := r.book(0)
		r.apply(b, on)
		r.waitPass("personal")
		b.Stop()
		if n := r.f.Calls(google.OpPhoto); n != tc.calls {
			t.Fatalf("at %v: %d fetched", tc.age, n)
		}
	}
}

// OnIndex is told of each account whose index in memory changed, outside
// the book's lock: a pass's commit, and an index Apply loads from disk.
func TestOnIndex(t *testing.T) {
	r := newRig(t)
	c := r.grant("me@example.com")
	r.f.SetConnections("me@example.com", r.person("Ada Example", "ada@example.com", "/ada", googletest.JPEGPhoto(40, 40)))
	hook := func(b *Book) chan string {
		ch := make(chan string, 16)
		b.o.OnIndex = func(account string) {
			b.Lookup(account, "ada@example.com") // under the lock, this never returns
			ch <- account
		}
		return ch
	}
	seen := hook(r.b)
	r.apply(r.b, map[string]state.Contact{"personal": c})
	r.waitPass("personal")
	select {
	case a := <-seen:
		if a != "personal" {
			t.Errorf("told of %q", a)
		}
	default:
		t.Fatal("a pass's commit told nothing")
	}
	r.b.Stop()

	b := r.book(time.Hour)
	seen = hook(b)
	r.apply(b, map[string]state.Contact{"personal": c})
	select {
	case a := <-seen:
		if a != "personal" {
			t.Errorf("told of %q", a)
		}
	default:
		t.Fatal("an index loaded from disk told nothing")
	}
	if _, ok := b.Lookup("personal", "ada@example.com"); !ok {
		t.Fatal("no index loaded")
	}
}
