package web

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/contacts"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/google/googletest"
	"github.com/jmckible/pneu/internal/push/state"
	"github.com/jmckible/pneu/internal/remote"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/unsub"
	"github.com/jmckible/pneu/internal/unsub/unsubtest"
)

// avatarFixture is the two-account fixture with contacts on for both on
// the fake Google, every sender below given a photo, and the server's
// sender checks answered by a fake resolver that publishes one key for
// signed.example and hale.example and counts its lookups.
type avatarFixture struct {
	t       *testing.T
	s       *Server
	g       *googletest.Fake
	book    *contacts.Book
	env     testmail.Env
	key     ed25519.PrivateKey
	root    string // the book's cache
	lookups atomic.Int32
	// gate, when set, holds every lookup until it is closed.
	gate atomic.Pointer[chan struct{}]
	n    int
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
		if g := f.gate.Load(); g != nil {
			select {
			case <-*g:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if name == "k1._domainkey.signed.example." || name == "k1._domainkey.hale.example." {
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
		googletest.Contact("Nell Example", "nell@signed.example"))
	f.g.SetConnections("robin@northwind.example",
		person("Cy Example", "cy@signed.example", "/cy"),
		person("Ada At Work", "ada@signed.example", "/ada-work"))
	f.book = contacts.NewBook(contacts.BookOptions{
		API:         f.g.API(),
		Credentials: func() (google.Credentials, error) { return f.g.Credentials(), nil },
		CacheRoot:   f.root,
		Clock:       f.g.Clock,
		Jitter:      func() time.Duration { return 0 },
		Logf:        func(string, ...any) {},
	})
	t.Cleanup(f.book.Stop)
	f.apply(map[string]state.Contact{"personal": personal, "work": work})
	eventually(t, "both accounts' first pass", func() bool {
		return f.book.Health("personal") == control.ContactsOK && f.book.Health("work") == control.ContactsOK
	})
	f.s.Contacts = f.book
	f.s.avatarWait = 5 * time.Second
	return f
}

var avatarGen uint64

func (f *avatarFixture) apply(accounts map[string]state.Contact) {
	f.t.Helper()
	avatarGen++
	if err := f.book.Apply(state.ContactsSnapshot{Contacts: state.Contacts{Generation: avatarGen, Client: f.g.ClientID, Accounts: accounts}}); err != nil {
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

// msg is a message from the header lines given, with id.
func (f *avatarFixture) msg(id string, lines ...string) string {
	f.n++
	date := time.Date(2026, 12, 1, 0, f.n, 0, 0, time.UTC).Format(time.RFC1123Z)
	return strings.Join(lines, "\n") + "\nTo: robin@hale.example\nSubject: photo " + id + "\nDate: " + date +
		"\nMessage-ID: <" + id + ">\n\nHello.\n"
}

func (f *avatarFixture) sign(msg, domain string) string {
	return unsubtest.Sign(msg, f.key, domain, "k1", "from:to:subject:date:message-id")
}

// deliver files each copy into personal's maildir, indexes them, and
// returns the thread's path.
func (f *avatarFixture) deliver(id string, copies ...string) string {
	f.t.Helper()
	acct := f.env.Account(f.t, "personal")
	for i, c := range copies {
		p := filepath.Join(acct.Root, "gmail", "mail", "cur", fmt.Sprintf("avatar-%s-%d:2,S", id, i))
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	acct.Notmuch(f.t, "new", "--quiet")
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

// A card shows its sender's photo only when the sender verifies as
// attention's does: From one mailbox, a signature by exactly its domain
// covering it, every copy agreeing. Nothing Gmail wrote counts.
func TestAvatarVerified(t *testing.T) {
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	cy := "/avatar/work/" + f.photo("work", "cy@signed.example")

	signed := f.sign(f.msg("ok@x", "From: Ada Example <ada@signed.example>"), "signed.example")
	unsigned := f.msg("dup-sig@x", "From: Ada Example <ada@signed.example>")
	listed := f.sign(f.msg("dup-hdr@x", "From: Ada Example <ada@signed.example>"), "signed.example")
	for _, c := range []struct {
		name   string
		id     string
		copies []string
		want   string
	}{
		{"verified", "ok@x", []string{signed}, ada},
		{"the other account's index", "cy@x", []string{f.sign(f.msg("cy@x", "From: Cy Example <cy@signed.example>"), "signed.example")}, cy},
		{"forged, no signature", "forged@x", []string{f.msg("forged@x", "From: Ada Example <ada@signed.example>")}, ""},
		{"signed by a parent domain", "parent@x", []string{f.sign(f.msg("parent@x", "From: Bo Example <bo@mail.signed.example>"), "signed.example")}, ""},
		{"signed by another domain", "other@x", []string{f.sign(f.msg("other@x", "From: Ada Example <ada@signed.example>"), "hale.example")}, ""},
		{"copies disagree on signatures", "dup-sig@x", []string{f.sign(unsigned, "signed.example"), unsigned}, ""},
		{"copies disagree on headers", "dup-hdr@x", []string{listed, "List-Id: <news.signed.example>\n" + listed}, ""},
		{"two From mailboxes", "two@x", []string{f.sign(f.msg("two@x", "From: Ada Example <ada@signed.example>, Eve <eve@signed.example>"), "signed.example")}, ""},
		{"two From fields", "twofields@x", []string{f.sign(f.msg("twofields@x", "From: Ada Example <ada@signed.example>\nFrom: Ada Example <ada@signed.example>"), "signed.example")}, ""},
		{"Gmail's word alone", "ar@x", []string{f.msg("ar@x", "Authentication-Results: mx.google.com; dkim=pass header.i=@signed.example header.s=k1; spf=pass; dmarc=pass\nFrom: Ada Example <ada@signed.example>")}, ""},
	} {
		got := f.cardPhoto(f.phonePage(f.deliver(c.id, c.copies...)))
		if got != c.want {
			t.Errorf("%s: photo %q, want %q", c.name, got, c.want)
		}
	}

	// A sender with no photo is never checked: no lookup.
	before := f.lookups.Load()
	if got := f.cardPhoto(f.phonePage(f.deliver("nell@x", f.sign(f.msg("nell@x", "From: Nell Example <nell@signed.example>"), "signed.example")))); got != "" {
		t.Errorf("no photo: %q", got)
	}
	if f.lookups.Load() != before {
		t.Error("a sender with no photo was checked")
	}

	// The user's own mail keeps its monogram, signed and with a photo.
	before = f.lookups.Load()
	own := f.deliver("own@x", f.sign(f.msg("own@x", "From: Robin Hale <robin@hale.example>"), "hale.example"))
	if got := f.cardPhoto(f.phonePage(own)); got != "" {
		t.Errorf("own: %q", got)
	}
	if f.lookups.Load() != before {
		t.Error("the user's own mail was checked")
	}

	// The desk draws none.
	desk := getOK(t, f.s, f.deliver("desk@x", f.sign(f.msg("desk@x", "From: Ada Example <ada@signed.example>"), "signed.example")))
	if strings.Contains(desk, "/avatar/") || strings.Contains(desk, `class="mono"`) {
		t.Error("the desk draws a photo")
	}
}

// A verdict is remembered: a thread opened twice is checked once. A
// render waits for a check at most its bound; one that hasn't finished
// renders initials and completes in the background, and the next render
// shows the photo.
func TestAvatarMemo(t *testing.T) {
	f := newAvatarFixture(t)
	ada := "/avatar/personal/" + f.photo("personal", "ada@signed.example")
	path := f.deliver("memo@x", f.sign(f.msg("memo@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	if got := f.cardPhoto(f.phonePage(path)); got != ada {
		t.Fatalf("first: %q", got)
	}
	n := f.lookups.Load()
	if n == 0 {
		t.Fatal("no lookup")
	}
	if got := f.cardPhoto(f.phonePage(path)); got != ada || f.lookups.Load() != n {
		t.Errorf("second: %q, %d lookups after %d", got, f.lookups.Load(), n)
	}

	// DNS that doesn't answer: the page comes within the bound, initials.
	gate := make(chan struct{})
	f.gate.Store(&gate)
	f.s.avatarWait = 100 * time.Millisecond
	slow := f.deliver("slow@x", f.sign(f.msg("slow@x", "From: Ada Example <ada@signed.example>"), "signed.example"))
	start := time.Now()
	if got := f.cardPhoto(f.phonePage(slow)); got != "" {
		t.Errorf("unfinished: %q", got)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the render waited %v", d)
	}
	// A render while it runs joins it, starting no second check.
	n = f.lookups.Load()
	if got := f.cardPhoto(f.phonePage(slow)); got != "" || f.lookups.Load() != n {
		t.Errorf("while running: %q, %d lookups after %d", got, f.lookups.Load(), n)
	}
	close(gate)
	eventually(t, "the check finishing", func() bool {
		f.s.senders.mu.Lock()
		defer f.s.senders.mu.Unlock()
		return len(f.s.senders.running) == 0
	})
	f.gate.Store(nil)
	n = f.lookups.Load()
	if got := f.cardPhoto(f.phonePage(slow)); got != ada || f.lookups.Load() != n {
		t.Errorf("after: %q", got)
	}

	// Another copy arriving is another message to check.
	acct := f.env.Account(t, "personal")
	if err := os.WriteFile(filepath.Join(acct.Root, "gmail", "mail", "cur", "avatar-memo-extra:2,S"),
		[]byte(f.msg("memo@x", "From: Ada Example <ada@signed.example>")), 0o644); err != nil {
		t.Fatal(err)
	}
	acct.Notmuch(t, "new", "--quiet")
	if got := f.cardPhoto(f.phonePage(path)); got != "" {
		t.Errorf("an unsigned copy joined: %q", got)
	}
}

// The memo keeps verdicts only, at most avatarMemo, the oldest going
// first; a check that failed for now records nothing.
func TestSenderMemo(t *testing.T) {
	var m senderMemo
	run := func(key string, v bool, err error) {
		t.Helper()
		_, known, done := m.check(key, func(context.Context) (bool, error) { return v, err })
		if known || done == nil {
			t.Fatalf("%s: known %v, done %v", key, known, done)
		}
		<-done
	}
	run("temp", false, unsub.ErrTemporary)
	if _, known := m.get("temp"); known {
		t.Error("a temporary failure remembered")
	}
	run("gone", false, errors.New("gone"))
	if _, known := m.get("gone"); known {
		t.Error("an error remembered")
	}
	for i := range avatarMemo + 1 {
		m.mu.Lock()
		m.putLocked(fmt.Sprint(i), i%2 == 0)
		m.mu.Unlock()
	}
	if _, known := m.get("0"); known {
		t.Error("the oldest kept past the bound")
	}
	if v, known := m.get("2"); !known || !v {
		t.Error("a verdict lost")
	}
	if len(m.verdicts) != avatarMemo || len(m.order) != avatarMemo {
		t.Errorf("%d verdicts, %d in order", len(m.verdicts), len(m.order))
	}
	if v, known, done := m.check("2", nil); !known || !v || done != nil {
		t.Error("a remembered verdict checked again")
	}

	// Past avatarPending checks waiting, none starts.
	hold := make(chan struct{})
	for i := range avatarPending {
		if _, _, done := m.check(fmt.Sprint("p", i), func(context.Context) (bool, error) { <-hold; return true, nil }); done == nil {
			t.Fatalf("check %d refused", i)
		}
	}
	if _, _, done := m.check("one more", func(context.Context) (bool, error) { return true, nil }); done != nil {
		t.Error("a check past the bound")
	}
	close(hold)
}

// The card's markup: the photo over the initials, on the phone only.
func TestAvatarCard(t *testing.T) {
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
