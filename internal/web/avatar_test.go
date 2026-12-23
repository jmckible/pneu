package web

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/contacts"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/google/googletest"
	"github.com/jmckible/pneu/internal/push/state"
	"github.com/jmckible/pneu/internal/remote"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/testmem"
	"github.com/jmckible/pneu/internal/testslot"
	"github.com/jmckible/pneu/internal/unsub"
	"github.com/jmckible/pneu/internal/unsub/unsubtest"
)

// avatarFixture is the two-account fixture with contacts on for both on
// the fake Google, every sender below given a photo, and the server's
// sender checks answered by a fake resolver that publishes one key for
// signed.example, hale.example, northwind.example and every gappssmtp.com
// signer, and counts its lookups.
type avatarFixture struct {
	t       *testing.T
	s       *Server
	g       *googletest.Fake
	book    *contacts.Book
	env     testmail.Env
	key     ed25519.PrivateKey
	root    string // the book's cache
	lookups atomic.Int32
	// inFlight is the lookups running now, most the most there were at once.
	inFlight, most atomic.Int32
	// gate, when set, holds every lookup until it is closed; fail, when
	// set, answers every lookup with a timeout.
	gate atomic.Pointer[chan struct{}]
	fail atomic.Bool
	n    int
	gen  uint64 // apply's generations
}

func newAvatarFixture(t *testing.T) *avatarFixture {
	t.Helper()
	f := &avatarFixture{t: t, env: testmail.Setup(t), root: filepath.Join(t.TempDir(), "contacts")}
	f.s = serverFor(t, f.env.Accounts)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.key = key
	record := unsubtest.KeyRecord(key.Public().(ed25519.PublicKey))
	f.s.unsubDKIM = &unsub.Verifier{LookupTXT: func(ctx context.Context, name string) ([]string, error) {
		f.lookups.Add(1)
		n := f.inFlight.Add(1)
		defer f.inFlight.Add(-1)
		for m := f.most.Load(); n > m && !f.most.CompareAndSwap(m, n); m = f.most.Load() {
		}
		if g := f.gate.Load(); g != nil {
			select {
			case <-*g:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if f.fail.Load() {
			return nil, &net.DNSError{Err: "timeout", Name: name, IsTimeout: true}
		}
		switch name {
		case "k1._domainkey.signed.example.", "k1._domainkey.hale.example.", "k1._domainkey.northwind.example.":
			return []string{record}, nil
		}
		if strings.HasPrefix(name, "k1._domainkey.") && strings.HasSuffix(name, ".gappssmtp.com.") {
			return []string{record}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}}

	f.g = googletest.New(t)
	// Each its own size, so each its own file.
	size := 30
	photo := func(path string) google.Photo {
		size++
		return google.Photo{URL: f.g.SetPhoto(google.PhotoHosts()[0], path, googletest.JPEGPhoto(size, size)),
			Meta: google.Meta{Primary: true, Source: google.SourceProfile}}
	}
	person := func(name, email, path string) google.Person {
		p := googletest.Contact(name, email)
		p.Photos = []google.Photo{photo(path)}
		return p
	}
	personal := f.grant("robin@hale.example")
	work := f.grant("robin@northwind.example")
	f.g.SetConnections("robin@hale.example",
		person("Ada Example", "ada@signed.example", "/ada"),
		person("Bo Example", "bo@mail.signed.example", "/bo"),
		person("Robin Hale", "robin@hale.example", "/robin"),
		person("Robin At Work", "robin@northwind.example", "/robin-work"),
		googletest.Contact("Nell Example", "nell@signed.example"))
	f.g.SetConnections("robin@northwind.example",
		person("Cy Example", "cy@signed.example", "/cy"),
		person("Ada At Work", "ada@signed.example", "/ada-work"))
	f.book = contacts.NewBook(contacts.BookOptions{
		API:       f.g.API(),
		CacheRoot: f.root,
		Clock:     f.g.Clock,
		Jitter:    func() time.Duration { return 0 },
		Logf:      func(string, ...any) {},
		OnIndex:   f.s.ContactsIndexed,
	})
	t.Cleanup(f.book.Stop)
	f.apply(map[string]state.Contact{"personal": personal, "work": work})
	eventually(t, "both accounts' first pass", func() bool {
		return f.book.Health("personal") == control.ContactsOK && f.book.Health("work") == control.ContactsOK
	})
	f.s.Contacts = f.book
	// The arrival passes' place: what is delivered from here on arrives.
	f.backfill("personal")
	return f
}

// arrive runs personal's arrival pass, as a sync's end would have it.
func (f *avatarFixture) arrive() {
	f.t.Helper()
	f.s.senderJob(context.Background(), senderJob{account: "personal"})
}

// backfill runs account's backfill, as a contacts index change would.
func (f *avatarFixture) backfill(account string) {
	f.t.Helper()
	f.s.senderJob(context.Background(), senderJob{account: account, backfill: true})
}

// restart leaves the passes as a new process finds them: no place, no
// retries, nothing taken, no sync landed and no verdicts.
func (f *avatarFixture) restart() {
	f.s.passes.mu.Lock()
	f.s.passes.place, f.s.passes.retry = nil, nil
	f.s.passes.taken, f.s.passes.landed = nil, nil
	f.s.passes.mu.Unlock()
	f.s.senders.mu.Lock()
	f.s.senders.verdicts, f.s.senders.order = nil, nil
	f.s.senders.mu.Unlock()
}

// refuseNotmuch has every notmuch call of s whose subcommand is sub fail
// while the returned file exists.
func refuseNotmuch(t *testing.T, s *Server, sub string) string {
	t.Helper()
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("no notmuch")
	}
	dir := t.TempDir()
	refuse := filepath.Join(dir, "refuse")
	script := filepath.Join(dir, "notmuch")
	writeScript(t, script, "#!/bin/sh\nif [ \"$1\" = "+sub+" ] && [ -e "+refuse+" ]; then echo refused >&2; exit 1; fi\nexec "+real+" \"$@\"\n")
	stubNotmuch(s, script)
	return refuse
}

func (f *avatarFixture) apply(accounts map[string]state.Contact) {
	f.t.Helper()
	f.gen++
	if err := f.book.Apply(state.ContactsSnapshot{Contacts: state.Contacts{Generation: f.gen, Client: f.g.ClientID, Accounts: accounts}}, f.g.Credentials()); err != nil {
		f.t.Fatal(err)
	}
}

// grant is a contacts grant for email through the fake's consent.
func (f *avatarFixture) grant(email string) state.Contact {
	f.t.Helper()
	f.g.AddUser(email)
	c, err := google.NewConsent(f.g.Credentials(), google.Contacts, email)
	if err != nil {
		f.t.Fatal(err)
	}
	raw, err := f.g.Approve(c.URL(), email)
	if err != nil {
		f.t.Fatal(err)
	}
	q, _ := remote.ParseCallback(raw)
	code, err := c.Callback(q)
	if err != nil {
		f.t.Fatal(err)
	}
	tok, err := f.g.API().Exchange(context.Background(), c, code)
	if err != nil {
		f.t.Fatal(err)
	}
	return state.Contact{State: state.On, Address: email, Sub: tok.Identity.Sub, Refresh: tok.Refresh, Granted: f.g.Clock.Now()}
}

// photo is the hash of addr's photo in account's index.
func (f *avatarFixture) photo(account, addr string) string {
	f.t.Helper()
	p, ok := f.book.Lookup(account, addr)
	if !ok || !contacts.ValidHash(p.Photo) {
		f.t.Fatalf("%s: no photo in %s", addr, account)
	}
	return p.Photo
}

// msg is a message from the header lines given, with id, dated now.
func (f *avatarFixture) msg(id string, lines ...string) string {
	f.n++
	return f.msgAt(time.Now().Add(time.Duration(f.n-1000)*time.Minute), id, lines...)
}

// msgAt is msg dated at.
func (f *avatarFixture) msgAt(at time.Time, id string, lines ...string) string {
	return strings.Join(lines, "\n") + "\nTo: robin@hale.example\nSubject: photo " + id + "\nDate: " + at.Format(time.RFC1123Z) +
		"\nMessage-ID: <" + id + ">\n\nHello.\n"
}

func (f *avatarFixture) sign(msg, domain string) string {
	return unsubtest.Sign(msg, f.key, domain, "k1", "from:to:subject:date:message-id")
}

// deliver files each copy into personal's maildir, indexes them in the
// inbox, and returns the thread's path.
func (f *avatarFixture) deliver(id string, copies ...string) string {
	f.t.Helper()
	return f.deliverAt(time.Time{}, true, id, copies...)
}

// deliverAt is deliver with the files' time at (now when zero), in the
// inbox or not.
func (f *avatarFixture) deliverAt(at time.Time, inbox bool, id string, copies ...string) string {
	f.t.Helper()
	acct := f.env.Account(f.t, "personal")
	for i, c := range copies {
		p := filepath.Join(acct.Root, "gmail", "mail", "cur", fmt.Sprintf("avatar-%s-%d:2,S", id, i))
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			f.t.Fatal(err)
		}
		if !at.IsZero() {
			if err := os.Chtimes(p, at, at); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	acct.Notmuch(f.t, "new", "--quiet")
	if inbox {
		acct.Notmuch(f.t, "tag", "+inbox", "--", testmail.QuoteID(id))
	}
	out := strings.TrimSpace(string(acct.Notmuch(f.t, "search", "--output=threads", testmail.QuoteID(id))))
	th, ok := strings.CutPrefix(out, "thread:")
	if !ok {
		f.t.Fatalf("%s: %q", id, out)
	}
	return "/t/personal/" + th
}

func (f *avatarFixture) phonePage(path string) string {
	f.t.Helper()
	w := phoneGet(f.s.PhoneHandler(pairedPhone()), path)
	if w.Code != http.StatusOK {
		f.t.Fatalf("%s: %d", path, w.Code)
	}
	return w.Body.String()
}

var monoRE = regexp.MustCompile(`<span class="mono" aria-hidden="true">[^<]*(?:<img alt="" src="([^"]*)">)?</span>`)

// cardPhoto is the src of the one card's photo on a page, "" for none.
func (f *avatarFixture) cardPhoto(page string) string {
	f.t.Helper()
	m := monoRE.FindAllStringSubmatch(page, -1)
	if len(m) != 1 {
		f.t.Fatalf("%d monograms", len(m))
	}
	return m[0][1]
}

func avatarReq(r *http.Request) {
	withCookie(r)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Sec-Fetch-Dest", "image")
}

// GET /avatar serves a photo the named account's index names, as /img
// serves an image, and answers anything else with the one 404.
func TestAvatarRoute(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := f.photo("personal", "ada@signed.example")
	cy := f.photo("work", "cy@signed.example")
	want, err := os.ReadFile(filepath.Join(f.root, "personal", "photos", ada+".jpg"))
	if err != nil {
		t.Fatal(err)
	}
	w := do(f.s, "GET", "/avatar/personal/"+ada, avatarReq)
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), want) || w.Header().Get("Content-Type") != "image/jpeg" ||
		w.Header().Get(PolicyHeader) != string(PolicyPart) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("named: %d %v", w.Code, w.Header())
	}
	if w := do(f.s, "GET", "/avatar/work/"+cy, avatarReq); w.Code != 200 {
		t.Errorf("work's own: %d", w.Code)
	}

	var notFound []byte
	for _, p := range []string{
		"/avatar/personal/" + strings.Repeat("0", 64), // well formed, unnamed
		"/avatar/work/" + ada,                         // another account's photo
		"/avatar/personal/" + cy,
		"/avatar/nobody/" + ada, // no such account
		"/avatar/personal/" + strings.ToUpper(ada),
		"/avatar/personal/" + ada[:63],
		"/avatar/personal/" + ada + "0",
		"/avatar/personal/" + ada + ".jpg",
		"/avatar/personal/index.json",
		"/avatar/personal/%2e%2e",
		"/avatar/%70ersonal/" + ada, // not the canonical path
	} {
		w := do(f.s, "GET", p, avatarReq)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", p, w.Code)
		}
		if notFound == nil {
			notFound = w.Body.Bytes()
		} else if !bytes.Equal(w.Body.Bytes(), notFound) {
			t.Errorf("%s: %q, another 404 than %q", p, w.Body, notFound)
		}
	}
	// Only an image load.
	for _, dest := range []string{"document", "empty", "iframe", ""} {
		w := do(f.s, "GET", "/avatar/personal/"+ada, func(r *http.Request) {
			avatarReq(r)
			r.Header.Set("Sec-Fetch-Dest", dest)
		})
		if w.Code != http.StatusForbidden {
			t.Errorf("dest %q: %d", dest, w.Code)
		}
	}

	// The phone listener serves it, an image load only.
	h := f.s.PhoneHandler(pairedPhone())
	if w := phoneGet(h, "/avatar/personal/"+ada, header("Sec-Fetch-Dest", "image")); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), want) ||
		w.Header().Get(PolicyHeader) != string(PolicyPart) {
		t.Errorf("phone: %d %v", w.Code, w.Header())
	}
	if w := phoneGet(h, "/avatar/personal/"+strings.Repeat("0", 64), header("Sec-Fetch-Dest", "image")); w.Code != http.StatusNotFound {
		t.Errorf("phone, unnamed: %d", w.Code)
	}
	if w := phoneGet(h, "/avatar/personal/"+ada, header("Sec-Fetch-Dest", "document")); w.Code != http.StatusForbidden {
		t.Errorf("phone, a document: %d", w.Code)
	}

	// Contacts off for personal: its photo is gone at once.
	f.apply(map[string]state.Contact{})
	if w := do(f.s, "GET", "/avatar/personal/"+ada, avatarReq); w.Code != http.StatusNotFound || !bytes.Equal(w.Body.Bytes(), notFound) {
		t.Errorf("off: %d", w.Code)
	}
	// No book at all.
	f.s.Contacts = nil
	if w := do(f.s, "GET", "/avatar/work/"+cy, avatarReq); w.Code != http.StatusNotFound {
		t.Errorf("no book: %d", w.Code)
	}
}

// A card shows its sender's photo only once a pass has verified the
// sender as attention's does: From one mailbox, a signature aligned with
// its domain (the domain or a parent short of a public suffix) covering
// it, every copy agreeing. Nothing Gmail wrote counts.
func TestAvatarVerified(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	cy := "/avatar/work/" + f.photo("work", "cy@signed.example")
	bo := "/avatar/personal/" + f.photo("personal", "bo@mail.signed.example")

	signed := f.sign(f.msg("ok@x", "From: Ada Example <ada@signed.example>"), "signed.example")
	unsigned := f.msg("dup-sig@x", "From: Ada Example <ada@signed.example>")
	listed := f.sign(f.msg("dup-hdr@x", "From: Ada Example <ada@signed.example>"), "signed.example")
	cases := []struct {
		name   string
		id     string
		copies []string
		want   string
	}{
		{"verified", "ok@x", []string{signed}, ada},
		{"the other account's index", "cy@x", []string{f.sign(f.msg("cy@x", "From: Cy Example <cy@signed.example>"), "signed.example")}, cy},
		{"forged, no signature", "forged@x", []string{f.msg("forged@x", "From: Ada Example <ada@signed.example>")}, ""},
		{"signed by a parent domain", "parent@x", []string{f.sign(f.msg("parent@x", "From: Bo Example <bo@mail.signed.example>"), "signed.example")}, bo},
		{"signed by another domain", "other@x", []string{f.sign(f.msg("other@x", "From: Ada Example <ada@signed.example>"), "hale.example")}, ""},
		{"Workspace's default signature", "ws@x", []string{f.sign(f.msg("ws@x", "From: Ada Example <ada@signed.example>"), "signed-example.20260707.gappssmtp.com")}, ada},
		{"Workspace's signature for another domain", "ws-other@x", []string{f.sign(f.msg("ws-other@x", "From: Ada Example <ada@signed.example>"), "hale-example.20260707.gappssmtp.com")}, ""},
		{"Workspace's signature, no date", "ws-nodate@x", []string{f.sign(f.msg("ws-nodate@x", "From: Ada Example <ada@signed.example>"), "signed-example.gappssmtp.com")}, ""},
		{"copies disagree on signatures", "dup-sig@x", []string{f.sign(unsigned, "signed.example"), unsigned}, ""},
		{"copies disagree on headers", "dup-hdr@x", []string{listed, "List-Id: <news.signed.example>\n" + listed}, ""},
		{"two From mailboxes", "two@x", []string{f.sign(f.msg("two@x", "From: Ada Example <ada@signed.example>, Eve <eve@signed.example>"), "signed.example")}, ""},
		{"two From fields", "twofields@x", []string{f.sign(f.msg("twofields@x", "From: Ada Example <ada@signed.example>\nFrom: Ada Example <ada@signed.example>"), "signed.example")}, ""},
		{"Gmail's word alone", "ar@x", []string{f.msg("ar@x", "Authentication-Results: mx.google.com; dkim=pass header.i=@signed.example header.s=k1; spf=pass; dmarc=pass\nFrom: Ada Example <ada@signed.example>")}, ""},
	}
	paths := map[string]string{}
	for _, c := range cases {
		paths[c.id] = f.deliver(c.id, c.copies...)
	}
	f.arrive()
	for _, c := range cases {
		if got := f.cardPhoto(f.phonePage(paths[c.id])); got != c.want {
			t.Errorf("%s: photo %q, want %q", c.name, got, c.want)
		}
	}

	// A sender with no photo is never checked: no lookup.
	before := f.lookups.Load()
	nell := f.deliver("nell@x", f.sign(f.msg("nell@x", "From: Nell Example <nell@signed.example>"), "signed.example"))
	f.arrive()
	f.backfill("personal")
	if got := f.cardPhoto(f.phonePage(nell)); got != "" {
		t.Errorf("no photo: %q", got)
	}
	if f.lookups.Load() != before {
		t.Error("a sender with no photo was checked")
	}
}

// docs/contacts.md C7: a render never checks a sender, never waits on a
// check and draws no photo without a verdict; the desk reads no verdict
// at all. Only a pass checks.
func TestAvatarRenderNeverChecks(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	var reads atomic.Int32
	f.s.senders.onGet = func() { reads.Add(1) }
	gate := make(chan struct{}) // DNS that never answers, until closed
	f.gate.Store(&gate)

	path := f.deliver("render@x", f.sign(f.msg("render@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	for range 3 {
		if got := f.cardPhoto(f.phonePage(path)); got != "" {
			t.Errorf("unchecked: %q", got)
		}
	}
	// Made with the gate shut and no key asked for: nothing to wait on.
	if n := f.lookups.Load(); n != 0 {
		t.Errorf("a render looked up %d keys", n)
	}
	if reads.Load() == 0 {
		t.Error("the phone's render read no verdict")
	}
	reads.Store(0)
	desk := getOK(t, f.s, path)
	if reads.Load() != 0 || f.lookups.Load() != 0 {
		t.Errorf("the desk read %d verdicts, looked up %d keys", reads.Load(), f.lookups.Load())
	}
	if strings.Contains(desk, "/avatar/") || strings.Contains(desk, `class="mono"`) {
		t.Error("the desk draws a photo")
	}

	close(gate)
	f.gate.Store(nil)
	f.arrive()
	if f.lookups.Load() == 0 {
		t.Fatal("the arrival pass looked nothing up")
	}
	n := f.lookups.Load()
	if got := f.cardPhoto(f.phonePage(path)); got != ada {
		t.Errorf("after the pass: %q", got)
	}
	reads.Store(0)
	desk = getOK(t, f.s, path)
	if reads.Load() != 0 || strings.Contains(desk, "/avatar/") || strings.Contains(desk, `class="mono"`) {
		t.Error("the desk read a verdict or drew a photo")
	}
	if f.lookups.Load() != n {
		t.Error("a render after the verdict looked up a key")
	}
}

// The arrival pass takes what changed since its place only if its file
// was written after the last pass began: a tag write on older mail (the
// reader's read or archive) never makes a check, which would tell its
// sender when. The backfill takes the inbox and the last 30 days, and is
// what a contacts index change runs.
func TestAvatarPasses(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	acct := f.env.Account(t, "personal")

	// Old mail, out of the inbox, read now: no pass checks it.
	long := time.Now().Add(-400 * 24 * time.Hour)
	old := f.deliverAt(long, false, "old@x", f.sign(f.msgAt(long, "old@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.backfill("personal")
	f.arrive()
	acct.Notmuch(t, "tag", "+unread", "--", testmail.QuoteID("old@x"))
	acct.Notmuch(t, "tag", "-unread", "--", testmail.QuoteID("old@x"))
	f.arrive()
	f.backfill("personal")
	if n := f.lookups.Load(); n != 0 {
		t.Errorf("old mail read: %d lookups", n)
	}
	if got := f.cardPhoto(f.phonePage(old)); got != "" {
		t.Errorf("old mail: %q", got)
	}

	// Two days old by its file, in the inbox: not an arrival, the
	// backfill's.
	twoDays := time.Now().Add(-48 * time.Hour)
	late := f.deliverAt(twoDays, true, "late@x", f.sign(f.msgAt(twoDays, "late@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.arrive()
	if n := f.lookups.Load(); n != 0 {
		t.Errorf("a two-day-old file was an arrival: %d lookups", n)
	}
	f.backfill("personal")
	if got := f.cardPhoto(f.phonePage(late)); got != ada {
		t.Errorf("backfilled: %q", got)
	}

	// The passes as the daemon runs them: a backfill at start, an arrival
	// pass on a sync's end, a backfill of every account when an index
	// changes.
	ran := make(chan senderJob, 16)
	f.s.passes.passed = func(j senderJob) { ran <- j }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.s.RunSenders(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	want := func(what string, jobs ...senderJob) {
		t.Helper()
		got := map[senderJob]bool{}
		for range jobs {
			select {
			case j := <-ran:
				got[j] = true
			case <-time.After(20 * time.Second):
				t.Fatalf("%s: ran %v, want %v", what, got, jobs)
			}
		}
		for _, j := range jobs {
			if !got[j] {
				t.Errorf("%s: ran %v, want %v", what, got, jobs)
			}
		}
	}
	both := []senderJob{{account: "personal", backfill: true}, {account: "work", backfill: true}}
	want("start", both...)
	now := f.deliver("now@x", f.sign(f.msg("now@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.s.ArriveSenders("personal")
	f.s.ArriveSenders("nobody")
	want("the first sync", senderJob{account: "personal"}, senderJob{account: "personal", backfill: true})
	if got := f.cardPhoto(f.phonePage(now)); got != ada {
		t.Errorf("arrived: %q", got)
	}
	f.s.ContactsIndexed("work")
	want("an index change", both...)
}

// A check that fails is no verdict, and the next pass tries it again; a
// verdict is remembered, and a pass checks no message twice.
func TestAvatarRetry(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	path := f.deliver("retry@x", f.sign(f.msg("retry@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.fail.Store(true)
	f.arrive()
	if f.lookups.Load() == 0 {
		t.Fatal("no lookup")
	}
	if got := f.cardPhoto(f.phonePage(path)); got != "" {
		t.Errorf("failed: %q", got)
	}
	f.fail.Store(false)
	f.arrive() // nothing new since its place: the retry alone
	if got := f.cardPhoto(f.phonePage(path)); got != ada {
		t.Errorf("retried: %q", got)
	}
	n := f.lookups.Load()
	f.arrive()
	f.backfill("personal")
	if f.lookups.Load() != n {
		t.Errorf("a verdict checked again: %d lookups after %d", f.lookups.Load(), n)
	}

	// Another copy arriving changes the files a verdict is for: the old
	// verdict doesn't stand for it.
	acct := f.env.Account(t, "personal")
	if err := os.WriteFile(filepath.Join(acct.Root, "gmail", "mail", "cur", "avatar-retry-extra:2,S"),
		[]byte(f.msg("retry@x", "From: Ada Example <ada@signed.example>")), 0o644); err != nil {
		t.Fatal(err)
	}
	acct.Notmuch(t, "new", "--quiet")
	f.arrive()
	if got := f.cardPhoto(f.phonePage(path)); got != "" {
		t.Errorf("an unsigned copy joined: %q", got)
	}
}

// The user's own sent mail, From the account's own address with Gmail's
// SENT label, shows the user's photo with no check: no pass looks it up
// and no verdict is kept. From the user's address without the label may
// be forged, and mail from the user's other account isn't this account's
// sent mail: both are checked as any sender is (docs/contacts.md C6).
func TestAvatarOwnMail(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	robin := "/avatar/personal/" + f.photo("personal", "robin@hale.example")
	work := "/avatar/personal/" + f.photo("personal", "robin@northwind.example")
	acct := f.env.Account(t, "personal")
	deliver := func(id, msg string, tags ...string) string {
		path := f.deliver(id, msg)
		if len(tags) > 0 {
			acct.Notmuch(t, append(append([]string{"tag"}, tags...), "--", testmail.QuoteID(id))...)
		}
		return path
	}
	// Sent copies are unsigned, as Gmail stores them.
	sent := deliver("sent@x", f.msg("sent@x", "From: Robin Hale <robin@hale.example>"), "+sent")
	forged := deliver("forged-me@x", f.msg("forged-me@x", "From: Robin Hale <robin@hale.example>"))
	otherSent := deliver("other-sent@x", f.msg("other-sent@x", "From: Robin At Work <robin@northwind.example>"), "+sent")
	f.arrive()
	f.backfill("personal")
	f.lookupsAre("own sent mail and unsigned mail", 0)
	for _, c := range []struct{ name, id, addr, path, want string }{
		{"sent", "sent@x", "robin@hale.example", sent, robin},
		{"the user's address, not sent", "forged-me@x", "robin@hale.example", forged, ""},
		{"sent, From the other account", "other-sent@x", "robin@northwind.example", otherSent, ""},
	} {
		if got := f.cardPhoto(f.phonePage(c.path)); got != c.want {
			t.Errorf("%s: photo %q, want %q", c.name, got, c.want)
		}
		msgs, err := f.s.byName["personal"].Headers(context.Background(), "id:"+c.id)
		if err != nil || len(msgs) != 1 {
			t.Fatal(c.id, err)
		}
		_, known := f.s.senders.get(senderKey("personal", c.id, msgs[0].Filename, c.addr))
		if want := c.id != "sent@x"; known != want {
			t.Errorf("%s: a verdict %v, want %v", c.name, known, want)
		}
	}

	// Mail between the user's accounts is checked like anyone's: From the
	// work address, signed by its domain, in personal without the label,
	// verifies and shows that address's photo; the user's address signed
	// by its own domain, without the label, likewise.
	between := deliver("between@x", f.sign(f.msg("between@x", "From: Robin At Work <robin@northwind.example>"), "northwind.example"))
	self := deliver("self@x", f.sign(f.msg("self@x", "From: Robin Hale <robin@hale.example>"), "hale.example"))
	f.arrive()
	f.lookupsAre("mail between the accounts", 2)
	if got := f.cardPhoto(f.phonePage(between)); got != work {
		t.Errorf("between the accounts: photo %q, want %q", got, work)
	}
	if got := f.cardPhoto(f.phonePage(self)); got != robin {
		t.Errorf("the user's address, signed: photo %q, want %q", got, robin)
	}
}

// A message is the arrival pass's only when its file is new: once its
// check has failed and its retries are spent, the reader's star, read or
// archive on it, or a label pulled, makes no check, which would tell its
// sender when (docs/contacts.md C7).
func TestAvatarTagWriteNoCheck(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	acct := f.env.Account(t, "personal")
	f.deliver("tagged@x", f.sign(f.msg("tagged@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.fail.Store(true)
	for range 1 + avatarRetries {
		f.arrive()
	}
	n := f.lookups.Load()
	if n != 1+avatarRetries {
		t.Fatalf("%d lookups, want the check and its %d retries", n, avatarRetries)
	}
	f.fail.Store(false)
	for _, change := range [][]string{{"+flagged"}, {"+unread"}, {"-unread"}, {"-inbox"}, {"+Label Pulled"}} {
		acct.Notmuch(t, append(append([]string{"tag"}, change...), "--", testmail.QuoteID("tagged@x"))...)
		f.arrive()
		f.arrive()
		if got := f.lookups.Load(); got != n {
			t.Fatalf("%s: %d lookups after %d", change[0], got, n)
		}
	}
}

// Spam and trash are listed as any mail is: mail in spam at arrival is
// checked then, and taking it out of spam later makes no check.
func TestAvatarSpamArrival(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	acct := f.env.Account(t, "personal")
	path := f.deliverAt(time.Time{}, false, "spam@x", f.sign(f.msg("spam@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	acct.Notmuch(t, "tag", "+spam", "--", testmail.QuoteID("spam@x"))
	f.arrive()
	n := f.lookups.Load()
	if n != 1 {
		t.Fatalf("spam at arrival: %d lookups", n)
	}
	acct.Notmuch(t, "tag", "-spam", "+inbox", "--", testmail.QuoteID("spam@x"))
	f.arrive()
	f.arrive()
	if got := f.lookups.Load(); got != n {
		t.Errorf("out of spam: %d lookups after %d", got, n)
	}
	if got := f.cardPhoto(f.phonePage(path)); got != ada {
		t.Errorf("out of spam: photo %q", got)
	}
}

// A backfill at start that fixes the arrival passes' place but can't read
// the mail it lists checks nothing. What came before it, since pneu
// started too, stays the backfill's: the reader's tag writes on it later
// make no check.
func TestAvatarStartBackfillFails(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	refuse := refuseNotmuch(t, f.s, "show")
	acct := f.env.Account(t, "personal")
	f.restart()
	f.deliverAt(time.Now(), true, "early@x", f.sign(f.msg("early@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	if err := os.WriteFile(refuse, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	f.backfill("personal")
	if err := os.Remove(refuse); err != nil {
		t.Fatal(err)
	}
	for _, change := range [][]string{{"+flagged"}, {"-unread"}, {"-inbox"}} {
		acct.Notmuch(t, append(append([]string{"tag"}, change...), "--", testmail.QuoteID("early@x"))...)
		f.arrive()
		f.arrive()
		if n := f.lookups.Load(); n != 0 {
			t.Fatalf("%s: %d lookups", change[0], n)
		}
	}
}

// However much mail arrives after a message whose check failed and whose
// retries are spent, the reader's star on it makes no check: nothing a
// pass forgets can make it new again.
func TestAvatarManyLaterNoCheck(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	acct := f.env.Account(t, "personal")
	f.deliver("before@x", f.sign(f.msg("before@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.fail.Store(true)
	for range 1 + avatarRetries {
		f.arrive()
	}
	n := f.lookups.Load()
	if n != 1+avatarRetries {
		t.Fatalf("%d lookups, want the check and its %d retries", n, avatarRetries)
	}
	f.fail.Store(false)
	for i := range 3 {
		id := fmt.Sprintf("later%d@x", i)
		f.deliver(id, f.sign(f.msg(id, "From: Nell Example <nell@signed.example>"), "signed.example"))
		f.arrive()
	}
	acct.Notmuch(t, "tag", "+flagged", "--", testmail.QuoteID("before@x"))
	f.arrive()
	f.arrive()
	if got := f.lookups.Load(); got != n {
		t.Errorf("starred after later mail: %d lookups after %d", got, n)
	}
}

// After a restart, a recent message past the backfill's cap (2,000 newer
// by Date) is checked by no pass, and archiving it makes no check.
func TestAvatarRestartPastCap(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	acct := f.env.Account(t, "personal")
	cur := filepath.Join(acct.Root, "gmail", "mail", "cur")
	for i := range avatarBackfill {
		id := fmt.Sprintf("filler%d@x", i)
		if err := os.WriteFile(filepath.Join(cur, "avatar-"+id+":2,S"), []byte(f.msgAt(time.Now(), id, "From: Nell Example <nell@signed.example>")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	two := time.Now().Add(-2 * time.Hour)
	f.deliver("capped@x", f.sign(f.msgAt(two, "capped@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.restart()
	f.backfill("personal")
	if n := f.lookups.Load(); n != 0 {
		t.Fatalf("the backfill looked up %d", n)
	}
	acct.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID("capped@x"))
	f.arrive()
	f.arrive()
	if n := f.lookups.Load(); n != 0 {
		t.Errorf("archived past the cap: %d lookups", n)
	}
}

// A check whose file moved between its headers' read and its
// verification (a flag change renames it) looked nothing up, and spends
// no retry: once the file holds still, the retry verifies it. A star
// after makes no check.
func TestAvatarMovedKeepsRetries(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	acct := f.env.Account(t, "personal")
	path := f.deliver("moved@x", f.sign(f.msg("moved@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.fail.Store(true)
	f.arrive()
	if n := f.lookups.Load(); n != 1 {
		t.Fatalf("%d lookups", n)
	}
	f.fail.Store(false)
	names := []string{"avatar-moved@x-0:2,S", "avatar-moved@x-0:2,RS"}
	cur := filepath.Join(acct.Root, "gmail", "mail", "cur")
	var at int
	f.s.senders.onGet = func() {
		// The pass has read the headers and is choosing what to check.
		if err := os.Rename(filepath.Join(cur, names[at]), filepath.Join(cur, names[1-at])); err != nil {
			t.Error(err)
		}
		at = 1 - at
	}
	for range avatarRetries + 1 {
		f.arrive()
		acct.Notmuch(t, "new", "--quiet")
	}
	f.s.senders.onGet = nil
	if n := f.lookups.Load(); n != 1 {
		t.Fatalf("a moved file looked up: %d", n)
	}
	f.arrive()
	if n := f.lookups.Load(); n != 2 {
		t.Errorf("the retry: %d lookups, want 2", n)
	}
	if got := f.cardPhoto(f.phonePage(path)); got != ada {
		t.Errorf("retried: %q", got)
	}
	acct.Notmuch(t, "tag", "+flagged", "--", testmail.QuoteID("moved@x"))
	f.arrive()
	f.arrive()
	if n := f.lookups.Load(); n != 2 {
		t.Errorf("starred: %d lookups", n)
	}
}

// The arrival pass's place is the revision its newest message has, so
// that message is listed by every pass after; quiet passes check it
// once and retry it avatarRetries times, no more.
func TestAvatarQuietPasses(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	f.deliver("newest@x", f.sign(f.msg("newest@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.fail.Store(true)
	for range 12 {
		f.arrive()
	}
	if n := f.lookups.Load(); n != 1+avatarRetries {
		t.Errorf("12 quiet passes: %d lookups, want %d", n, 1+avatarRetries)
	}
}

// A pass whose listing fails looks nothing up, and a retry it was given
// keeps its tries.
func TestAvatarListingFailure(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	refuse := refuseNotmuch(t, f.s, "show")
	f.deliver("listing@x", f.sign(f.msg("listing@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.fail.Store(true)
	f.arrive()
	if n := f.lookups.Load(); n != 1 {
		t.Fatalf("%d lookups", n)
	}
	if err := os.WriteFile(refuse, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 * avatarRetries {
		f.arrive()
	}
	if n := f.lookups.Load(); n != 1 {
		t.Fatalf("a failed listing looked up: %d", n)
	}
	if err := os.Remove(refuse); err != nil {
		t.Fatal(err)
	}
	for range 2 * avatarRetries {
		f.arrive()
	}
	if n := f.lookups.Load(); n != 1+avatarRetries {
		t.Errorf("after failed listings: %d lookups, want %d", n, 1+avatarRetries)
	}
}

// A verdict is its account's, its message's and its address's: one that
// differs in any of them is another.
func TestSenderKey(t *testing.T) {
	t.Parallel()
	var m senderMemo
	m.max = 10
	files := []string{"cur/a:2,S"}
	m.put(senderKey("personal", "a@x", files, "ada@signed.example"), true)
	if v, known := m.get(senderKey("personal", "a@x", []string{"new/a"}, "ADA@signed.example")); !known || !v {
		t.Error("the same message, its flags and the address's case aside, isn't known")
	}
	for name, key := range map[string]string{
		"account": senderKey("work", "a@x", files, "ada@signed.example"),
		"id":      senderKey("personal", "b@x", files, "ada@signed.example"),
		"address": senderKey("personal", "a@x", files, "eve@signed.example"),
		"files":   senderKey("personal", "a@x", []string{"cur/a:2,S", "cur/b:2,S"}, "ada@signed.example"),
	} {
		if _, known := m.get(key); known {
			t.Errorf("only the %s differs: the same verdict", name)
		}
	}
}

// The memo keeps verdicts only, at most its bound, the oldest going
// first; the server's bound covers every account's backfill.
func TestSenderMemo(t *testing.T) {
	t.Parallel()
	var m senderMemo
	m.max = 100
	for i := range m.max + 1 {
		m.put(fmt.Sprint(i), i%2 == 0)
	}
	if _, known := m.get("0"); known {
		t.Error("the oldest kept past the bound")
	}
	if v, known := m.get("2"); !known || !v {
		t.Error("a verdict lost")
	}
	if len(m.verdicts) != m.max || len(m.order) != m.max {
		t.Errorf("%d verdicts, %d in order", len(m.verdicts), len(m.order))
	}
	s := serverFor(t, testmail.Setup(t).Accounts)
	if s.senders.max < avatarBackfill*len(s.Accounts) {
		t.Errorf("the memo holds %d, less than %d accounts' backfill", s.senders.max, len(s.Accounts))
	}
}

// Checks run at most avatarChecks at once, each within avatarCheckTime.
// The passes run in bubbles and the fixture outside them: its fake Google
// is on real sockets, which stop a bubble's clock.
func TestAvatarCheckBounds(t *testing.T) {
	t.Parallel()
	if avatarChecks != 4 || avatarCheckTime != 20*time.Second {
		t.Errorf("%d checks at once, each within %v", avatarChecks, avatarCheckTime)
	}
	f := newAvatarFixture(t)
	if f.s.checkTime != avatarCheckTime {
		t.Errorf("a check's bound: %v", f.s.checkTime)
	}
	for i := range 2*avatarChecks + 1 {
		id := fmt.Sprintf("many%d@x", i)
		f.deliver(id, f.sign(f.msg(id, "From: Ada Example <ada@signed.example>"), "signed.example"))
	}
	testmem.Bubble(t, func(t *testing.T) {
		gate := make(chan struct{})
		free := sync.OnceFunc(func() { close(gate) })
		defer free()
		f.gate.Store(&gate)
		done := make(chan struct{})
		go func() { f.arrive(); close(done) }()
		synctest.Wait() // every check that will start before one ends has
		if n, most := f.inFlight.Load(), f.most.Load(); n != avatarChecks || most != avatarChecks {
			t.Errorf("%d at once, %d at most", n, most)
		}
		free()
		<-done
		if n := f.most.Load(); n != avatarChecks {
			t.Errorf("%d at once", n)
		}
		if n := f.lookups.Load(); n != 2*avatarChecks+1 {
			t.Errorf("%d lookups", n)
		}
	})

	// A check whose lookups never answer ends at its bound: no verdict. The
	// verifier gives each lookup 5s and tries five signatures, so by itself
	// it would go on for 25.
	hang := f.msg("hang@x", "From: Ada Example <ada@signed.example>")
	for range 5 {
		hang = f.sign(hang, "signed.example")
	}
	path := f.deliver("hang@x", hang)
	testmem.Bubble(t, func(t *testing.T) {
		never := make(chan struct{})
		f.gate.Store(&never)
		start := time.Now()
		f.arrive()
		if took := time.Since(start); took != avatarCheckTime {
			t.Errorf("the pass gave the check %v, want %v", took, avatarCheckTime)
		}
	})
	if got := f.cardPhoto(f.phonePage(path)); got != "" {
		t.Errorf("timed out: %q", got)
	}
}

// /avatar serves only a JPEG, and only a file the index names: a file in
// photos/ it doesn't name, or one that isn't a JPEG, is the one 404.
func TestAvatarFiles(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := f.photo("personal", "ada@signed.example")
	photos := filepath.Join(f.root, "personal", "photos")
	jpeg, err := os.ReadFile(filepath.Join(photos, ada+".jpg"))
	if err != nil {
		t.Fatal(err)
	}
	stray := strings.Repeat("5a", 32)
	if err := os.WriteFile(filepath.Join(photos, stray+".jpg"), jpeg, 0o600); err != nil {
		t.Fatal(err)
	}
	if file, err := f.book.OpenPhoto("personal", stray); !errors.Is(err, contacts.ErrNoPhoto) {
		if file != nil {
			file.Close()
		}
		t.Errorf("a file the index doesn't name opened: %v", err)
	}
	if w := do(f.s, "GET", "/avatar/personal/"+stray, avatarReq); w.Code != http.StatusNotFound {
		t.Errorf("a file the index doesn't name: %d", w.Code)
	}

	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("\x00", 64))
	if err := os.WriteFile(filepath.Join(photos, ada+".jpg"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	if w := do(f.s, "GET", "/avatar/personal/"+ada, avatarReq); w.Code != http.StatusNotFound {
		t.Errorf("a PNG: %d", w.Code)
	}
}

// The card's markup: the photo over the initials, on the phone only.
func TestAvatarCard(t *testing.T) {
	t.Parallel()
	pages, err := parsePages()
	if err != nil {
		t.Fatal(err)
	}
	src := "/avatar/personal/" + strings.Repeat("ab", 32)
	data := threadPage{
		Page:    Page{Origin: "http://pneu.localhost:7317", Title: "Hello", Label: viewLabel{Epoch: "00000000000000e1", Gen: 1}},
		Account: "personal", Thread: "00000000000000a1", Subject: "Hello",
		Messages: []messageView{
			{ID: "a@x", MsgID: "a@x", Pos: 1, Class: "message", FromName: "Robin Hale", FromAddr: "robin@example.com", Monogram: "RH", Avatar: src, Kind: "text"},
			{ID: "b@x", MsgID: "b@x", Pos: 2, Class: "message", FromName: "Kai", FromAddr: "kai@example.com", Monogram: "K", Kind: "text"},
		},
		Total: 2,
	}
	render := func(phone bool) string {
		data.Phone = phone
		var b strings.Builder
		if err := pages["thread"].ExecuteTemplate(&b, "base", data); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	phone, desk := render(true), render(false)
	for _, want := range []string{
		`<span class="mono" aria-hidden="true">RH<img alt="" src="` + src + `"></span><div class="from">`,
		`<span class="mono" aria-hidden="true">K</span><div class="from">`,
	} {
		if !strings.Contains(phone, want) {
			t.Errorf("phone: no %q", want)
		}
	}
	if strings.Contains(desk, "/avatar/") || strings.Contains(desk, "<img") {
		t.Error("desk: a photo")
	}
}

// app.js removes a photo that fails to load, whether it failed before
// the script ran or after, and the initials show; one that loads stays.
// In headless Chromium, on the phone's handler over TLS on a loopback
// port of its own (as TestShellWorkerBrowser's rig).
func TestAvatarBrowser(t *testing.T) {
	t.Parallel()
	bin := chromium(t)
	testslot.Browser(t, 1)
	f := newAvatarFixture(t)
	path := f.deliver("browser@x", f.sign(f.msg("browser@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.arrive()
	if f.cardPhoto(f.phonePage(path)) == "" {
		t.Fatal("no photo to fail")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	h := f.s.PhoneHandler(previewPhone{pairedPhone(), addr, &previewNotify{}})
	var gone atomic.Bool // every photo answers 404, as one removed since the render
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if gone.Load() && strings.HasPrefix(r.URL.Path, "/avatar/") {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.StartTLS()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	d, err := startChromium(t, bin, "https://"+addr, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.close)
	p := &composeBrowser{t, d, "https://" + addr}
	state := `[...document.querySelectorAll('article.message .mono')].map((m) => m.textContent + ':' + [...m.querySelectorAll('img')].map((i) => i.complete && i.naturalWidth > 0).join()).join(' ')`

	if _, err := d.do("navigate", map[string]any{"url": p.origin + path}); err != nil {
		t.Fatal(err)
	}
	p.wait(state, "AE:true")

	// One that fails after the script ran: the error event.
	p.js(`const i = document.createElement('img'); i.alt = ''; i.src = '/avatar/personal/` + strings.Repeat("0", 64) + `'; document.querySelector('article.message .mono').append(i)`)
	p.wait(state, "AE:true")

	// One that failed before it: the state the script finds.
	gone.Store(true)
	if _, err := d.do("navigate", map[string]any{"url": p.origin + path + "?again"}); err != nil {
		t.Fatal(err)
	}
	p.wait(`document.readyState`, "complete")
	p.wait(state, "AE:")
	p.want(`getComputedStyle(document.querySelector('article.message .mono')).color !== 'rgba(0, 0, 0, 0)'`, "true")
}

// place is personal's arrival passes' place.
func (f *avatarFixture) place() senderPlace {
	f.s.passes.mu.Lock()
	defer f.s.passes.mu.Unlock()
	return f.s.passes.place["personal"]
}

// lookupsAre fails the test unless there have been want lookups.
func (f *avatarFixture) lookupsAre(what string, want int32) {
	f.t.Helper()
	if n := f.lookups.Load(); n != want {
		f.t.Fatalf("%s: %d lookups, want %d", what, n, want)
	}
}

// A file lieer dates a little before the last pass began (Gmail received
// it while that sync ran) is still an arrival, within avatarSlack of it;
// a tag write on it later never takes it again, and one dated further
// back is not an arrival.
func TestAvatarArrivalSlack(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	acct := f.env.Account(t, "personal")
	// Started an hour ago, so the slack, not the start, bounds the passes.
	f.restart()
	f.s.now = func() time.Time { return time.Now().Add(-time.Hour) }
	f.backfill("personal")
	f.s.now = time.Now
	f.arrive()
	f.lookupsAre("no mail", 0)

	burst := f.place().began.Add(-time.Minute)
	f.deliverAt(burst, true, "burst@x", f.sign(f.msg("burst@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.fail.Store(true)
	f.arrive()
	f.lookupsAre("a minute before the last pass", 1)
	for range avatarRetries {
		f.arrive()
	}
	f.lookupsAre("its retries", 1+avatarRetries)
	f.fail.Store(false)
	for _, change := range [][]string{{"+flagged"}, {"-unread"}, {"-inbox"}} {
		acct.Notmuch(t, append(append([]string{"tag"}, change...), "--", testmail.QuoteID("burst@x"))...)
		f.arrive()
		f.lookupsAre(change[0]+" on a message taken", 1+avatarRetries)
	}

	stale := f.place().began.Add(-avatarSlack - time.Minute)
	path := f.deliverAt(stale, true, "stale@x", f.sign(f.msg("stale@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.arrive()
	f.lookupsAre("16 minutes before the last pass", 1+avatarRetries)
	if got := f.cardPhoto(f.phonePage(path)); got != "" {
		t.Errorf("stale: %q", got)
	}

	// Once the passes' window has moved past it, the taken set lets it go.
	f.s.now = func() time.Time { return time.Now().Add(avatarSlack + time.Minute) }
	f.arrive()
	f.arrive()
	f.s.now = time.Now
	f.s.passes.mu.Lock()
	_, kept := f.s.passes.taken["personal"]["burst@x"]
	f.s.passes.mu.Unlock()
	if kept {
		t.Error("taken past the window")
	}
}

// After a restart no pass has slack before the start: a tag write on mail
// dated five minutes before it makes no check, on the first pass or any
// after.
func TestAvatarRestartNoSlack(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	acct := f.env.Account(t, "personal")
	// Dated long ago and out of the inbox, so no backfill lists it.
	long := time.Now().Add(-400 * 24 * time.Hour)
	f.deliverAt(time.Now().Add(-5*time.Minute), false, "before@x", f.sign(f.msgAt(long, "before@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.restart()
	f.backfill("personal")
	for _, change := range [][]string{{"+flagged"}, {"+unread"}, {"-unread"}, {"+inbox"}} {
		acct.Notmuch(t, append(append([]string{"tag"}, change...), "--", testmail.QuoteID("before@x"))...)
		f.arrive()
		f.arrive()
		f.lookupsAre(change[0], 0)
	}
}

// Each account's first sync after start asks for one backfill after its
// arrival pass, so mail it pulled, received while pneu was down and so
// dated before start, is checked then. Later syncs ask for none.
func TestAvatarFirstSyncBackfill(t *testing.T) {
	t.Parallel()
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	drain := func() []senderJob {
		var ran []senderJob
		for {
			j, ok := f.s.passes.next()
			if !ok {
				return ran
			}
			ran = append(ran, j)
			f.s.senderJob(context.Background(), j)
		}
	}
	// The start: a backfill of each account, the indexes' included.
	f.restart()
	drain()
	f.backfill("personal")
	f.backfill("work")
	down := time.Now().Add(-2 * time.Hour)
	path := f.deliverAt(down, true, "down@x", f.sign(f.msgAt(down, "down@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	f.arrive()
	f.lookupsAre("an arrival pass", 0)

	f.s.ArriveSenders("personal")
	if got, want := drain(), []senderJob{{account: "personal"}, {account: "personal", backfill: true}}; !slices.Equal(got, want) {
		t.Fatalf("the first sync: %v, want %v", got, want)
	}
	f.lookupsAre("the first sync's backfill", 1)
	if got := f.cardPhoto(f.phonePage(path)); got != ada {
		t.Errorf("pulled while down: %q", got)
	}
	f.s.ArriveSenders("personal")
	f.s.ArriveSenders("work")
	if got, want := drain(), []senderJob{{account: "personal"}, {account: "work"}, {account: "work", backfill: true}}; !slices.Equal(got, want) {
		t.Errorf("later syncs: %v, want %v", got, want)
	}
}
