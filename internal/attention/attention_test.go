package attention

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/testmail"
	"github.com/jmckible/pneu/internal/unsub"
	"github.com/jmckible/pneu/internal/unsub/unsubtest"
)

// fixture is the personal fixture account with a signing key published,
// through a fake resolver, for every domain the tests sign as. Its known
// correspondents are set by the test, not read from sent mail.
type fixture struct {
	t     *testing.T
	acct  testmail.Account
	nm    notmuch.Account
	mail  *fakeKnown
	key   ed25519.PrivateKey
	v     *unsub.Verifier
	dir   string
	clock time.Time
	mu    sync.Mutex
	n     int
	// looked are the DKIM key names asked for; slow, domains whose lookup
	// times out.
	looked []string
	slow   map[string]bool
}

// fakeKnown is the real account with Recipients replaced; onMessage, if
// set, runs as Message is asked for.
type fakeKnown struct {
	notmuch.Account
	mu        sync.Mutex
	sent      []string
	reads     int
	onMessage func()
	// broken: Message for these ids, and Headers for one id query while
	// brokenHeaders is set, fail as a database that didn't answer does.
	broken        map[string]bool
	brokenHeaders bool
	// onIDs, if set, runs as Headers is asked for an id query; onSent as
	// Recipients is asked for.
	onIDs, onSent func()
	// filenames, if set, rewrites the files Message answers with.
	filenames func([]string) []string
}

var errDatabase = errors.New("notmuch: database locked")

func (f *fakeKnown) Message(ctx context.Context, id string) (notmuch.Message, error) {
	if f.onMessage != nil {
		f.onMessage()
	}
	f.mu.Lock()
	broken := f.broken[id]
	f.mu.Unlock()
	if broken {
		return notmuch.Message{}, errDatabase
	}
	m, err := f.Account.Message(ctx, id)
	if err == nil && f.filenames != nil {
		m.Filename = f.filenames(m.Filename)
	}
	return m, err
}

func (f *fakeKnown) Headers(ctx context.Context, query string) ([]notmuch.Message, error) {
	f.mu.Lock()
	broken := f.brokenHeaders && strings.HasPrefix(query, "(id:")
	onIDs := f.onIDs
	f.mu.Unlock()
	if onIDs != nil && strings.HasPrefix(query, "(id:") {
		onIDs()
	}
	if broken {
		return nil, errDatabase
	}
	return f.Account.Headers(ctx, query)
}

func (f *fakeKnown) breakMessage(id string, broken bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken == nil {
		f.broken = map[string]bool{}
	}
	f.broken[id] = broken
}

func (f *fakeKnown) Recipients(context.Context, string) ([]notmuch.AddressEntry, error) {
	if f.onSent != nil {
		f.onSent()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	var out []notmuch.AddressEntry
	for _, a := range f.sent {
		out = append(out, notmuch.AddressEntry{Address: a})
	}
	return out, nil
}

var signers = []string{"github.com", "friend.example", "friend.example.org", "example.org", "evil.example", "hale.example", "news.example", "co.uk"}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	env := testmail.Setup(t)
	a := env.Account(t, "personal")
	nm := notmuch.Account{Name: a.Name, Email: a.Email, ConfigPath: a.NotmuchConfig, Maildir: filepath.Join(a.Root, "gmail", "mail")}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	record := unsubtest.KeyRecord(key.Public().(ed25519.PublicKey))
	f := &fixture{t: t, acct: a, nm: nm, mail: &fakeKnown{Account: nm, sent: []string{"friend@friend.example", "pal@mail.friend.example", "friend@example.org", "robin@hale.example", "boss@company.co.uk"}},
		key: key, dir: filepath.Join(t.TempDir(), "state", "attention"), clock: time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC),
		slow: map[string]bool{}}
	f.v = &unsub.Verifier{LookupTXT: func(_ context.Context, name string) ([]string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.looked = append(f.looked, name)
		for _, d := range signers {
			if name == "k1._domainkey."+d+"." {
				if f.slow[d] {
					return nil, &net.DNSError{Err: "timeout", Name: name, IsTimeout: true}
				}
				return []string{record}, nil
			}
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}}
	// Only the messages each test delivers are in the inbox.
	a.Notmuch(t, "tag", "-inbox", "--", "tag:inbox")
	return f
}

func (f *fixture) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clock
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	f.clock = f.clock.Add(d)
	f.mu.Unlock()
}

func (f *fixture) engine(o Options) *Engine {
	o.Dir = f.dir
	o.Accounts = []Account{{Name: "personal", Maildir: f.nm.Maildir, Mail: f.mail}}
	o.Own = []string{"robin@hale.example", "Robin@Northwind.example"}
	o.Verifier = f.v
	o.Now = f.now
	e := New(o)
	f.t.Cleanup(e.Close)
	return e
}

// lookups returns and clears the key names asked for.
func (f *fixture) lookups() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.looked
	f.looked = nil
	return l
}

// files are the message's files as notmuch has them.
func (f *fixture) files(id string) []string {
	f.t.Helper()
	msgs, err := f.nm.Headers(context.Background(), notmuch.IDsQuery([]string{id}))
	if err != nil || len(msgs) != 1 {
		f.t.Fatalf("%s: %v %v", id, msgs, err)
	}
	return msgs[0].Filename
}

// msg is a message with id and the given header lines (LF), dated so that
// each delivery is newer than the last.
func (f *fixture) msg(id string, lines ...string) string {
	f.n++
	date := time.Date(2026, 12, 1, 0, f.n, 0, 0, time.UTC).Format(time.RFC1123Z)
	return strings.Join(lines, "\n") + "\nTo: robin@hale.example\nSubject: s " + id + "\nDate: " + date +
		"\nMessage-ID: <" + id + ">\n\nHello.\n"
}

func (f *fixture) sign(msg, domain string) string {
	return unsubtest.Sign(msg, f.key, domain, "k1", "from:to:subject:date:message-id")
}

// deliver writes a file into the maildir, indexes it, and puts its message
// in the inbox, unread, as new mail arrives. Its file is a day old by the
// fixture's clock, so it is never an arrival (arrive makes one).
func (f *fixture) deliver(name, id, msg string) string {
	f.t.Helper()
	p := filepath.Join(f.acct.Root, "gmail", "mail", "cur", name+":2,")
	if err := os.WriteFile(p, []byte(msg), 0o644); err != nil {
		f.t.Fatal(err)
	}
	f.touch(p, f.now().Add(-24*time.Hour))
	f.acct.Notmuch(f.t, "new", "--quiet")
	f.acct.Notmuch(f.t, "tag", "+inbox", "+unread", "--", testmail.QuoteID(id))
	return p
}

func (f *fixture) decide(e *Engine, id string) Verdict {
	f.t.Helper()
	m, err := readMessage(f.nm.Maildir, f.files(id))
	if err != nil {
		f.t.Fatal(err)
	}
	defer m.close()
	a := e.accts["personal"]
	a.mu.Lock()
	rules, rev := a.file.Rules, a.file.Revision
	a.mu.Unlock()
	v, _, err := e.judgeFor(a, rules, rev, f.now()).decide(context.Background(), id, m, false)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

// pass runs one pass synchronously.
func (f *fixture) pass(e *Engine) {
	e.pass(context.Background(), e.accts["personal"])
}

func want(t *testing.T, name string, got Verdict, kind Kind, level Level, final, verified bool) {
	t.Helper()
	if got.Kind != kind || got.Attention != level || got.Final != final || got.Verified != verified {
		t.Errorf("%s: %+v, want %q %q final=%v verified=%v", name, got, kind, level, final, verified)
	}
}

func TestDecide(t *testing.T) {
	f := newFixture(t)
	gh := func(id, reason string) string {
		return f.msg(id, "From: GitHub <notifications@github.com>", "X-GitHub-Reason: "+reason,
			"List-Id: owner/repo <repo.owner.github.com>", "List-Unsubscribe: <mailto:u@github.com>")
	}
	ghSigned := func(id, reason, domain string) string {
		return unsubtest.Sign(gh(id, reason), f.key, domain, "k1", "from:to:subject:x-github-reason:message-id")
	}
	type tc struct {
		id, msg  string
		kind     Kind
		level    Level
		final    bool
		verified bool
	}
	cases := []tc{
		{"gh1@x", ghSigned("gh1@x", "review_requested", "github.com"), KindNotification, Today, true, true},
		{"gh2@x", ghSigned("gh2@x", "mention", "github.com"), KindNotification, Today, true, true},
		{"gh3@x", ghSigned("gh3@x", "subscribed", "github.com"), KindNotification, Later, true, true},
		// A GitHub header without github.com's signature is only bulk mail.
		{"gh4@x", gh("gh4@x", "review_requested"), KindBulk, Later, false, false},
		{"gh5@x", ghSigned("gh5@x", "review_requested", "evil.example"), KindBulk, Later, false, false},
		{"gh6@x", f.sign(f.msg("gh6@x", "From: notifications@evil.example", "X-GitHub-Reason: mention"), "evil.example"), KindNone, Today, false, false},

		{"p1@x", f.sign(f.msg("p1@x", "From: Friend <Friend@Friend.example>"), "friend.example"), KindPerson, Now, true, true},
		// Alignment is relaxed: d= a parent of From's domain is aligned
		// down to its registrable domain, never a public suffix (co.uk).
		{"p2@x", f.sign(f.msg("p2@x", "From: pal@mail.friend.example"), "friend.example"), KindPerson, Now, true, true},
		{"p2b@x", f.sign(f.msg("p2b@x", "From: boss@company.co.uk"), "co.uk"), KindNone, Today, false, false},
		// A spoofed known correspondent: unsigned, or signed by someone else.
		{"p3@x", f.msg("p3@x", "From: friend@friend.example"), KindNone, Today, false, false},
		{"p4@x", f.sign(f.msg("p4@x", "From: friend@friend.example"), "evil.example"), KindNone, Today, false, false},
		// d= a child of From's domain is not aligned.
		{"p5@x", f.sign(f.msg("p5@x", "From: friend@example.org"), "friend.example.org"), KindNone, Today, false, false},
		// Two From headers, or one with two mailboxes.
		{"p6@x", f.sign(f.msg("p6@x", "From: friend@friend.example", "From: friend@friend.example"), "friend.example"), KindNone, Today, false, false},
		{"p7@x", f.sign(f.msg("p7@x", "From: friend@friend.example, pal@mail.friend.example"), "friend.example"), KindNone, Today, false, false},
		// Group syntax, even of one known mailbox, is not a mailbox.
		{"p7b@x", f.sign(f.msg("p7b@x", "From: Friends: friend@friend.example;"), "friend.example"), KindNone, Today, false, false},
		{"p7c@x", f.sign(f.msg("p7c@x", "From: Friends:;"), "friend.example"), KindNone, Today, false, false},
		// Quoted display names and comments may hold , ; : < >.
		{"p7d@x", f.sign(f.msg("p7d@x", `From: "Doe, Jo; <x@y> :" <friend@friend.example>`), "friend.example"), KindPerson, Now, true, true},
		{"p7e@x", f.sign(f.msg("p7e@x", "From: friend@friend.example (a, b; c: <d>)"), "friend.example"), KindPerson, Now, true, true},
		// The user's own address, though it is in sent mail and verifies.
		{"p8@x", f.sign(f.msg("p8@x", "From: Robin <robin@hale.example>"), "hale.example"), KindNone, Today, false, false},
		// An unknown sender that verifies.
		{"p9@x", f.sign(f.msg("p9@x", "From: stranger@friend.example"), "friend.example"), KindNone, Today, false, false},
		// Known, verified, but automatic or bulk.
		// Auto-Submitted is a machine's mail, as bulk headers are: a
		// notification at Later, for the model to place.
		{"p10@x", f.sign(f.msg("p10@x", "From: friend@friend.example", "Auto-Submitted: auto-replied"), "friend.example"), KindNotification, Later, false, false},
		{"p11@x", f.sign(f.msg("p11@x", "From: friend@friend.example", "Auto-Submitted: no"), "friend.example"), KindPerson, Now, true, true},
		{"p12@x", f.sign(f.msg("p12@x", "From: friend@friend.example", "Precedence: bulk"), "friend.example"), KindBulk, Later, false, false},
		{"p13@x", f.sign(f.msg("p13@x", "From: friend@friend.example", "Precedence: first-class"), "friend.example"), KindPerson, Now, true, true},

		{"b1@x", f.msg("b1@x", "From: news@news.example", "List-Unsubscribe: <https://news.example/u>"), KindBulk, Later, false, false},
		{"o1@x", f.msg("o1@x", "From: shop@shop.example"), KindNone, Today, false, false},
		{"a1@x", f.msg("a1@x", "From: app@app.example", "Auto-Submitted: auto-generated"), KindNotification, Later, false, false},
		{"a2@x", f.msg("a2@x", "From: app@app.example", "Auto-Submitted: auto-generated", "List-Unsubscribe: <https://app.example/u>"), KindBulk, Later, false, false},
		{"a3@x", f.msg("a3@x", "From: app@app.example", "Auto-Submitted: No"), KindNone, Today, false, false},
	}
	for i, c := range cases {
		f.deliver(fmt.Sprintf("d%02d", i), c.id, c.msg)
	}
	e := f.engine(Options{})
	for _, c := range cases {
		want(t, c.id, f.decide(e, c.id), c.kind, c.level, c.final, c.verified)
	}
	// Only From's own domain or an aligned parent is ever looked up: a
	// signature by any other costs no DNS.
	for _, n := range f.lookups() {
		if n != "k1._domainkey.github.com." && n != "k1._domainkey.friend.example." && n != "k1._domainkey.hale.example." {
			t.Errorf("looked up %s", n)
		}
	}
}

func TestDuplicateFiles(t *testing.T) {
	f := newFixture(t)
	good := f.sign(f.msg("dup1@x", "From: friend@friend.example"), "friend.example")
	f.deliver("dup1a", "dup1@x", good)
	f.deliver("dup1b", "dup1@x", good)
	// The same id, one copy signed and one forged with another From.
	f.deliver("dup2a", "dup2@x", f.sign(f.msg("dup2@x", "From: friend@friend.example"), "friend.example"))
	f.n--
	f.deliver("dup2b", "dup2@x", f.msg("dup2@x", "From: pal@mail.friend.example"))
	// Same headers, only one copy signed.
	f.deliver("dup3a", "dup3@x", f.sign(f.msg("dup3@x", "From: friend@friend.example"), "friend.example"))
	f.n--
	f.deliver("dup3b", "dup3@x", f.msg("dup3@x", "From: friend@friend.example"))

	e := f.engine(Options{})
	want(t, "agreeing copies", f.decide(e, "dup1@x"), KindPerson, Now, true, true)
	want(t, "disagreeing From", f.decide(e, "dup2@x"), KindNone, Today, false, false)
	want(t, "one copy unsigned", f.decide(e, "dup3@x"), KindNone, Today, false, false)
	for _, id := range []string{"dup2@x", "dup3@x"} {
		if p, err := e.Preview(context.Background(), "personal", id); !errors.Is(err, ErrNoSender) {
			t.Errorf("preview of disagreeing copies %s: %+v %v", id, p, err)
		}
	}
	if p, err := e.Preview(context.Background(), "personal", "dup1@x"); err != nil || !p.Verified {
		t.Errorf("preview of agreeing copies: %+v %v", p, err)
	}
}

func TestRules(t *testing.T) {
	f := newFixture(t)
	list := func(id, from string) string {
		return f.msg(id, "From: "+from, "List-Id: The team <team.example.org>", "List-Unsubscribe: <mailto:u@example.org>")
	}
	signList := func(m, domain string) string {
		return unsubtest.Sign(m, f.key, domain, "k1", "from:to:subject:date:message-id:list-id")
	}
	f.deliver("r1", "l1@x", signList(list("l1@x", "alice@example.org"), "example.org"))
	// A forged List-Id, signed by its own sender, borrowing the list's rule.
	f.deliver("r2", "l2@x", signList(list("l2@x", "attacker@evil.example"), "evil.example"))
	f.deliver("r3", "l3@x", list("l3@x", "alice@example.org"))
	// A genuine message from the list's domain whose signature doesn't
	// cover List-Id: the header could have been added after signing.
	f.deliver("r3b", "l4@x", f.sign(list("l4@x", "alice@example.org"), "example.org"))
	f.deliver("r4", "f1@x", f.sign(f.msg("f1@x", "From: boss@example.org"), "example.org"))
	f.deliver("r5", "f2@x", f.msg("f2@x", "From: boss@example.org"))
	f.deliver("r6", "f3@x", f.sign(f.msg("f3@x", "From: boss@example.org", "List-Id: <other.example.org>"), "example.org"))
	f.deliver("r7", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))

	e := f.engine(Options{})
	ctx := context.Background()
	p, err := e.Preview(ctx, "personal", "l1@x")
	if err != nil || p != (Preview{Account: "personal", Message: "l1@x", List: "team.example.org", Domain: "example.org", Verified: true}) {
		t.Fatalf("list preview: %+v %v", p, err)
	}
	if _, err := e.CreateRule(p, Now); err != nil {
		t.Fatal(err)
	}
	want(t, "the list, verified under its domain", f.decide(e, "l1@x"), KindBulk, Now, true, true)
	want(t, "a forged List-Id", f.decide(e, "l2@x"), KindBulk, Today, true, true)
	want(t, "the list, unsigned", f.decide(e, "l3@x"), KindBulk, Today, true, false)
	want(t, "List-Id not signed", f.decide(e, "l4@x"), KindBulk, Today, true, true)
	if p, err := e.Preview(ctx, "personal", "l4@x"); err != nil || p != (Preview{Account: "personal", Message: "l4@x", List: "team.example.org"}) {
		t.Errorf("preview with List-Id unsigned: %+v %v", p, err)
	}

	p, err = e.Preview(ctx, "personal", "f2@x")
	if err != nil || p != (Preview{Account: "personal", Message: "f2@x", From: "boss@example.org"}) {
		t.Fatalf("from preview: %+v %v", p, err)
	}
	if _, err := e.CreateRule(p, Now); err != nil {
		t.Fatal(err)
	}
	want(t, "from rule, verified", f.decide(e, "f1@x"), KindNone, Now, true, true)
	want(t, "from rule, unsigned", f.decide(e, "f2@x"), KindNone, Today, true, false)
	want(t, "from rule, but a list message", f.decide(e, "f3@x"), KindBulk, Later, false, false)

	// A rule lowers whatever the sender, verified or not.
	p, _ = e.Preview(ctx, "personal", "p1@x")
	if _, err := e.CreateRule(p, Never); err != nil {
		t.Fatal(err)
	}
	want(t, "a rule lowers a known correspondent", f.decide(e, "p1@x"), KindNone, Never, true, false)

	// Under a rule, Auto-Submitted mail is a notification, as a list's is
	// bulk.
	f.deliver("r8", "n1@x", f.msg("n1@x", "From: app@app.example", "Auto-Submitted: auto-generated"))
	p, _ = e.Preview(ctx, "personal", "n1@x")
	if _, err := e.CreateRule(p, Never); err != nil {
		t.Fatal(err)
	}
	want(t, "a rule over Auto-Submitted mail", f.decide(e, "n1@x"), KindNotification, Never, true, false)

	// A preview's domain can't be claimed for an unverified one.
	if _, err := e.CreateRule(Preview{Account: "personal", List: "team.example.org", Domain: "example.org"}, Now); err == nil {
		t.Error("a domain without verification was accepted")
	}
	if _, err := e.CreateRule(Preview{Account: "personal", From: "x@y.example", List: "team.example.org"}, Now); err == nil {
		t.Error("both from and list accepted")
	}
	if _, err := e.CreateRule(Preview{Account: "work", From: "x@y.example"}, Now); !errors.Is(err, ErrOff) {
		t.Errorf("an account with attention off: %v", err)
	}
}

// A verdict that moves only in who decided it is a change a list shows (a
// Later or Noise row names it: docs/inbox.md, 5). Kept mail under a rule at
// Today moves from pneu's own rule to the user's and nothing else: the
// pass that applies the rule, and the one after its undo, both run
// OnChange.
func TestRuleSameVerdictChanges(t *testing.T) {
	f := newFixture(t)
	f.deliver("k1", "k1@x", f.msg("k1@x", "From: News <news@news.example>", "List-Id: <weekly.news.example>"))
	f.read("k1@x")
	var changes []string
	e := f.engine(Options{OnChange: func(a string) { changes = append(changes, a) }})
	f.pass(e)
	before, _ := e.Verdict("personal", "k1@x")
	if !before.Kept || before.Ruled || before.Attention != Today {
		t.Fatalf("before the rule: %+v", before)
	}
	p, err := e.Preview(context.Background(), "personal", "k1@x")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := e.CreateRule(p, Today)
	if err != nil {
		t.Fatal(err)
	}
	changes = nil
	f.pass(e)
	ruled, _ := e.Verdict("personal", "k1@x")
	if !ruled.Ruled {
		t.Fatalf("under the rule: %+v", ruled)
	}
	if ruled.Kind != before.Kind || ruled.Attention != before.Attention || ruled.By != before.By || ruled.Final != before.Final || ruled.Verified != before.Verified {
		t.Fatalf("more than who decided moved: %+v, then %+v", before, ruled)
	}
	if len(changes) != 1 {
		t.Errorf("the rule's pass: OnChange %v", changes)
	}
	if _, err := e.Apply(inv); err != nil {
		t.Fatal(err)
	}
	changes = nil
	f.pass(e)
	if v, _ := e.Verdict("personal", "k1@x"); v.Ruled || !v.Kept {
		t.Fatalf("after the undo: %+v", v)
	}
	if len(changes) != 1 {
		t.Errorf("the undo's pass: OnChange %v", changes)
	}
}

func TestPass(t *testing.T) {
	f := newFixture(t)
	f.deliver("a1", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))
	f.deliver("a2", "b1@x", f.msg("b1@x", "From: news@news.example", "List-Id: <weekly.news.example>"))
	f.deliver("a3", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	var changes []string
	readOnly := true
	e := f.engine(Options{ReadOnly: func(string) bool { return readOnly }, OnChange: func(a string) { changes = append(changes, a) }})

	f.pass(e)
	if _, ok := e.Verdict("personal", "p1@x"); ok || len(changes) != 0 {
		t.Fatal("a pass ran on a read-only account")
	}
	readOnly = false
	f.pass(e)
	if len(changes) != 1 || changes[0] != "personal" {
		t.Fatalf("OnChange: %v", changes)
	}
	if l := e.Highest("personal", []string{"b1@x", "p1@x"}); l != Now {
		t.Errorf("highest = %s", l)
	}
	if l := e.Highest("personal", []string{"b1@x"}); l != Later {
		t.Errorf("highest = %s", l)
	}
	if l := e.Highest("personal", []string{"b1@x", "unjudged@x"}); l != Today {
		t.Errorf("unjudged counts as today: %s", l)
	}
	if l := e.Highest("work", []string{"b1@x"}); l != Today || e.On("work") || e.Health("work") != HealthOff {
		t.Errorf("an account with attention off: %s", l)
	}
	if h := e.Health("personal"); h != HealthOK {
		t.Errorf("health %s", h)
	}
	// Nothing new: no change, no write.
	f.pass(e)
	if len(changes) != 1 {
		t.Fatalf("a pass with nothing to judge changed something: %v", changes)
	}

	// The file reads back the same.
	disk, err := load(f.dir, "personal")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p1@x", "b1@x", "o1@x"} {
		a, _ := e.Verdict("personal", id)
		b, ok := disk.Verdicts[id]
		if !ok || !a.equal(b) {
			t.Errorf("%s: %+v reloaded as %+v", id, a, b)
		}
	}
	fi, err := os.Stat(filepath.Join(f.dir, "personal.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", fi, err)
	}
	if di, _ := os.Stat(f.dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode())
	}

	// Out of the inbox: stamped, kept 30 days, then dropped; back in the
	// inbox, the stamp goes.
	f.acct.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID("b1@x"), "or", testmail.QuoteID("o1@x"))
	f.pass(e)
	v, ok := e.Verdict("personal", "b1@x")
	if !ok || !v.Out.Equal(f.now()) {
		t.Fatalf("out of the inbox: %+v %v", v, ok)
	}
	f.advance(10 * 24 * time.Hour)
	f.acct.Notmuch(t, "tag", "+inbox", "--", testmail.QuoteID("o1@x"))
	f.pass(e)
	if v, _ := e.Verdict("personal", "o1@x"); !v.Out.IsZero() {
		t.Fatalf("back in the inbox: %+v", v)
	}
	f.advance(20*24*time.Hour + time.Second)
	f.pass(e)
	if _, ok := e.Verdict("personal", "b1@x"); ok {
		t.Fatal("a verdict out of the inbox 30 days was kept")
	}
	if _, ok := e.Verdict("personal", "o1@x"); !ok {
		t.Fatal("a verdict back in the inbox was dropped")
	}
}

func TestFirstPassWindow(t *testing.T) {
	f := newFixture(t)
	defer func(n int) { firstPass = n }(firstPass)
	firstPass = 2
	for i, id := range []string{"w1@x", "w2@x", "w3@x"} {
		f.deliver("w"+string(rune('a'+i)), id, f.msg(id, "From: shop@shop.example"))
	}
	e := f.engine(Options{})
	f.pass(e)
	for id, judged := range map[string]bool{"w1@x": false, "w2@x": true, "w3@x": true} {
		if _, ok := e.Verdict("personal", id); ok != judged {
			t.Errorf("%s judged %v", id, ok)
		}
	}
	// New mail is judged; the backlog below the oldest verdict stays.
	f.deliver("w4", "w4@x", f.msg("w4@x", "From: shop@shop.example"))
	f.deliver("w5", "w5@x", f.msg("w5@x", "From: shop@shop.example"))
	f.pass(e)
	for id, judged := range map[string]bool{"w1@x": false, "w4@x": true, "w5@x": true} {
		if _, ok := e.Verdict("personal", id); ok != judged {
			t.Errorf("%s judged %v", id, ok)
		}
	}
}

func TestCorrection(t *testing.T) {
	f := newFixture(t)
	f.deliver("c1", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))
	f.deliver("c2", "p2@x", f.sign(f.msg("p2@x", "From: friend@friend.example"), "friend.example"))
	f.deliver("c3", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	e := f.engine(Options{})
	f.pass(e)
	before, _ := e.Verdict("personal", "p1@x")
	want(t, "before", before, KindPerson, Now, true, true)

	f.advance(time.Minute)
	inv, err := e.SetUser("personal", []string{"p1@x", "new@x", "p1@x"}, Later)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Account() != "personal" || strings.Join(inv.Messages(), ",") != "p1@x,new@x" {
		t.Fatalf("inverse %v %v", inv.Account(), inv.Messages())
	}
	v, _ := e.Verdict("personal", "p1@x")
	if v.By != ByUser || v.Attention != Later || !v.Final || v.Kind != KindPerson || !v.Verified {
		t.Fatalf("user verdict %+v", v)
	}
	// A pass never overwrites it, rules changing or not.
	f.pass(e)
	if v2, _ := e.Verdict("personal", "p1@x"); !v2.equal(v) {
		t.Fatalf("a pass replaced a user verdict: %+v", v2)
	}
	// The inverse restores exactly: p1's verdict, and no verdict for new@x.
	if u, err := e.Apply(inv); err != nil || strings.Join(u.Restored, ",") != "p1@x,new@x" || len(u.Kept) != 0 {
		t.Fatalf("apply: %+v %v", u, err)
	}
	if v, _ := e.Verdict("personal", "p1@x"); !v.equal(before) {
		t.Fatalf("restored %+v, was %+v", v, before)
	}
	if _, ok := e.Verdict("personal", "new@x"); ok {
		t.Fatal("the inverse left a verdict that wasn't there")
	}
	if disk, _ := load(f.dir, "personal"); !disk.Verdicts["p1@x"].equal(before) {
		t.Fatalf("restored on disk %+v, was %+v", v, before)
	}

	// A rule: the next pass re-decides what it matches, and its inverse
	// puts back what it replaced.
	p, err := e.Preview(context.Background(), "personal", "p2@x")
	if err != nil {
		t.Fatal(err)
	}
	inv1, err := e.CreateRule(p, Later)
	if err != nil {
		t.Fatal(err)
	}
	f.pass(e)
	for _, id := range []string{"p1@x", "p2@x"} {
		v, _ := e.Verdict("personal", id)
		want(t, "under the rule "+id, v, KindPerson, Later, true, false)
	}
	if v, _ := e.Verdict("personal", "o1@x"); v.Attention != Today {
		t.Errorf("an unmatched message changed: %+v", v)
	}
	f.advance(time.Minute)
	inv2, err := e.CreateRule(p, Never)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.accts["personal"].file.Rules; len(got) != 1 || got[0].Attention != Never {
		t.Fatalf("replacing rule: %+v", got)
	}
	if u, err := e.Apply(inv2); err != nil || !u.Rule {
		t.Fatalf("apply: %+v %v", u, err)
	}
	if got := e.accts["personal"].file.Rules; len(got) != 1 || got[0].Attention != Later || !got[0].At.Equal(f.now().Add(-time.Minute)) {
		t.Fatalf("inverse of a replacement: %+v", got)
	}
	if u, err := e.Apply(inv1); err != nil || !u.Rule {
		t.Fatalf("apply: %+v %v", u, err)
	}
	if got := e.accts["personal"].file.Rules; len(got) != 0 {
		t.Fatalf("inverse of a creation: %+v", got)
	}
	f.pass(e)
	v, _ = e.Verdict("personal", "p2@x")
	want(t, "rule undone", v, KindPerson, Now, true, true)

	for _, bad := range [][]string{nil, {""}, {"a\nb"}, {strings.Repeat("x", MaxID+1)}} {
		if _, err := e.SetUser("personal", bad, Today); err == nil {
			t.Errorf("SetUser(%q) accepted", bad)
		}
	}
	if _, err := e.SetUser("personal", []string{"p1@x"}, Level("urgent")); err == nil {
		t.Error("a bad level accepted")
	}
}

// A correction made while a pass decides wins: the pass commits only over
// what it read, under the rules it read.
func TestCorrectionRacesPass(t *testing.T) {
	f := newFixture(t)
	f.deliver("x1", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))
	f.deliver("x2", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	e := f.engine(Options{})
	e.beforeCommit = func(string) {
		e.beforeCommit = nil
		if _, err := e.SetUser("personal", []string{"p1@x"}, Never); err != nil {
			t.Fatal(err)
		}
	}
	f.pass(e)
	v, _ := e.Verdict("personal", "p1@x")
	if v.By != ByUser || v.Attention != Never {
		t.Fatalf("the pass overwrote a correction: %+v", v)
	}
	if v, ok := e.Verdict("personal", "o1@x"); !ok || v.Attention != Today {
		t.Fatalf("the rest of the pass: %+v %v", v, ok)
	}

	// A rule made mid-pass: nothing the pass decided under the old rules
	// is committed; the next pass decides under the new ones.
	f.deliver("x3", "p2@x", f.sign(f.msg("p2@x", "From: pal@mail.friend.example"), "friend.example"))
	e.beforeCommit = func(string) {
		e.beforeCommit = nil
		p, err := e.Preview(context.Background(), "personal", "p2@x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.CreateRule(p, Later); err != nil {
			t.Fatal(err)
		}
	}
	f.pass(e)
	if _, ok := e.Verdict("personal", "p2@x"); ok {
		t.Fatal("a pass committed under rules that had changed")
	}
	f.pass(e)
	v, _ = e.Verdict("personal", "p2@x")
	want(t, "next pass", v, KindNone, Later, true, false)
}

func TestKnownRefresh(t *testing.T) {
	f := newFixture(t)
	f.mail.sent = nil
	f.deliver("k1", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))
	e := f.engine(Options{})
	f.pass(e)
	v, _ := e.Verdict("personal", "p1@x")
	want(t, "not yet written to", v, KindNone, Today, false, false)
	reads := f.mail.reads

	f.mail.sent = []string{"Friend@Friend.example"}
	f.deliver("k2", "p2@x", f.sign(f.msg("p2@x", "From: friend@friend.example"), "friend.example"))
	e.Kick("personal")
	<-e.accts["personal"].kick
	f.pass(e)
	v, _ = e.Verdict("personal", "p2@x")
	want(t, "written to since", v, KindPerson, Now, true, true)
	if f.mail.reads != reads+1 {
		t.Errorf("sent recipients read %d times, want once more", f.mail.reads-reads)
	}
}

func TestKickCoalesces(t *testing.T) {
	f := newFixture(t)
	e := f.engine(Options{})
	e.Kick("personal")
	e.Kick("personal")
	e.KickAll()
	e.Kick("nobody")
	if n := len(e.accts["personal"].kick); n != 1 {
		t.Fatalf("%d kicks pending", n)
	}
}

func TestRun(t *testing.T) {
	f := newFixture(t)
	f.deliver("u1", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	done := make(chan string, 1)
	e := f.engine(Options{OnChange: func(a string) { done <- a }})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { e.Run(ctx); close(stopped) }()
	e.KickAll()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("no pass")
	}
	cancel()
	<-stopped
}

var key = fileKey([]string{"/m/cur/a:2,S"})

func TestStoreRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "attention")
	at := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)
	f := File{Revision: 3, Verdicts: map[string]Verdict{
		"a@x":     {Kind: KindBulk, Attention: Later, By: ByRule, At: at, Files: key, Rev: 2, Tries: 2, Retry: at.Add(time.Hour)},
		"b\"<>@x": {Kind: KindPerson, Attention: Now, By: ByRule, Final: true, Verified: true, At: at, Out: at.Add(time.Hour), Files: key, Rev: 3, Ruled: true},
		"c@x":     {Attention: Never, By: ByUser, Final: true, At: at},
		"d@x":     {Kind: KindNoise, Attention: Never, By: ByModel, At: at, Files: key, Tries: MaxTries},
	}, Rules: []Rule{
		{From: "a@example.com", Attention: Now, At: at},
		{List: "x.example.org", Domain: "example.org", Attention: Never, At: at},
		{List: "y.example.org", Attention: Later, At: at},
	}}
	if got, err := load(dir, "personal"); err != nil || len(got.Verdicts) != 0 || len(got.Rules) != 0 {
		t.Fatalf("no directory: %+v %v", got, err)
	}
	if err := save(dir, "personal", f); err != nil {
		t.Fatal(err)
	}
	got, err := load(dir, "personal")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Verdicts) != len(f.Verdicts) || len(got.Rules) != len(f.Rules) || got.Revision != 3 {
		t.Fatalf("%+v", got)
	}
	for id, v := range f.Verdicts {
		if !got.Verdicts[id].equal(v) {
			t.Errorf("%s: %+v, wrote %+v", id, got.Verdicts[id], v)
		}
	}
	for i, r := range f.Rules {
		if g := got.Rules[i]; g.From != r.From || g.List != r.List || g.Domain != r.Domain || g.Attention != r.Attention || !g.At.Equal(r.At) {
			t.Errorf("rule %d: %+v, wrote %+v", i, g, r)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "personal.json"))
	if !strings.Contains(string(b), `{"from":"a@example.com","attention":"now","at":"2026-12-11T18:00:00Z"}`) ||
		!strings.Contains(string(b), `{"list":"y.example.org","domain":"","attention":"later","at":"2026-12-11T18:00:00Z"}`) {
		t.Errorf("file: %s", b)
	}
	// Writing refuses what reading would refuse.
	for name, bad := range map[string]File{
		"user not final":      {Verdicts: map[string]Verdict{"a@x": {Attention: Today, By: ByUser, At: at}}},
		"model at now":        {Verdicts: map[string]Verdict{"a@x": {Attention: Now, By: ByModel, At: at, Files: key}}},
		"rule now unverified": {Verdicts: map[string]Verdict{"a@x": {Attention: Now, By: ByRule, Final: true, At: at, Files: key}}},
		"automatic, no files": {Verdicts: map[string]Verdict{"a@x": {Attention: Today, By: ByRule, At: at}}},
		"user with files":     {Verdicts: map[string]Verdict{"a@x": {Attention: Today, By: ByUser, Final: true, At: at, Files: key}}},
		"rev ahead":           {Verdicts: map[string]Verdict{"a@x": {Attention: Today, By: ByRule, At: at, Files: key, Rev: 1}}},
		"retry, no tries":     {Verdicts: map[string]Verdict{"a@x": {Attention: Today, By: ByRule, At: at, Files: key, Retry: at}}},
		"retry at max tries":  {Verdicts: map[string]Verdict{"a@x": {Attention: Today, By: ByRule, At: at, Files: key, Tries: MaxTries, Retry: at}}},
		"ruled by a model":    {Verdicts: map[string]Verdict{"a@x": {Attention: Today, By: ByModel, At: at, Files: key, Ruled: true}}},
		"two rules":           {Rules: []Rule{{From: "a@b.example", Attention: Now, At: at}, {From: "a@b.example", Attention: Never, At: at}}},
		"uppercase from":      {Rules: []Rule{{From: "A@b.example", Attention: Now, At: at}}},
	} {
		if err := save(dir, "personal", bad); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
}

func TestStoreRefuses(t *testing.T) {
	const at = `"2026-12-11T18:00:00Z"`
	verdict := `{"kind":"bulk","attention":"later","by":"rule","final":false,"verified":false,"at":` + at + `,"files":"` + key + `"}`
	good := `{"version":1,"revision":0,"verdicts":{"a@x":` + verdict + `},"rules":[]}`
	if _, err := parse([]byte(good)); err != nil {
		t.Fatalf("good: %v", err)
	}
	for name, body := range map[string]string{
		"duplicate key":    `{"version":1,"version":1,"revision":0,"verdicts":{},"rules":[]}`,
		"duplicate id":     `{"version":1,"revision":0,"verdicts":{"a@x":` + verdict + `,"a@x":` + verdict + `},"rules":[]}`,
		"unknown field":    `{"version":1,"revision":0,"verdicts":{},"rules":[],"extra":1}`,
		"missing field":    `{"version":1,"revision":0,"verdicts":{}}`,
		"trailing":         good + `{}`,
		"null":             `{"version":1,"revision":0,"verdicts":null,"rules":[]}`,
		"version":          `{"version":2,"verdicts":{},"rules":[]}`,
		"bad kind":         `{"version":1,"revision":0,"verdicts":{"a@x":{"kind":"spam","attention":"later","by":"rule","final":false,"verified":false,"at":` + at + `}},"rules":[]}`,
		"bad level":        `{"version":1,"revision":0,"verdicts":{"a@x":{"kind":"","attention":"Later","by":"rule","final":false,"verified":false,"at":` + at + `}},"rules":[]}`,
		"missing verified": `{"version":1,"revision":0,"verdicts":{"a@x":{"kind":"","attention":"later","by":"rule","final":false,"at":` + at + `}},"rules":[]}`,
		"bad time":         `{"version":1,"revision":0,"verdicts":{"a@x":{"kind":"","attention":"later","by":"rule","final":false,"verified":false,"at":"2026-12-11T18:00:00+01:00"}},"rules":[]}`,
		"string bool":      `{"version":1,"revision":0,"verdicts":{"a@x":{"kind":"","attention":"later","by":"rule","final":"false","verified":false,"at":` + at + `}},"rules":[]}`,
		"rule both":        `{"version":1,"revision":0,"verdicts":{},"rules":[{"from":"a@b.example","list":"x.example.org","domain":"","attention":"now","at":` + at + `}]}`,
		"rule from domain": `{"version":1,"revision":0,"verdicts":{},"rules":[{"from":"a@b.example","domain":"b.example","attention":"now","at":` + at + `}]}`,
		"rule no domain":   `{"version":1,"revision":0,"verdicts":{},"rules":[{"list":"x.example.org","attention":"now","at":` + at + `}]}`,
		"rule bad list":    `{"version":1,"revision":0,"verdicts":{},"rules":[{"list":"nodot","domain":"","attention":"now","at":` + at + `}]}`,
		"missing revision": `{"version":1,"verdicts":{},"rules":[]}`,
		"files not hex":    `{"version":1,"revision":0,"verdicts":{"a@x":{"kind":"","attention":"later","by":"rule","final":false,"verified":false,"at":` + at + `,"files":"xyz"}},"rules":[]}`,
		"tries over":       `{"version":1,"revision":0,"verdicts":{"a@x":{"kind":"","attention":"later","by":"rule","final":false,"verified":false,"at":` + at + `,"files":"` + key + `","tries":6}},"rules":[]}`,
		"control in id":    `{"version":1,"revision":0,"verdicts":{"a\u0000@x":` + verdict + `},"rules":[]}`,
		"not an object":    `[]`,
	} {
		if _, err := parse([]byte(body)); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

func TestStoreFiles(t *testing.T) {
	at := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)
	one := File{Verdicts: map[string]Verdict{"a@x": {Attention: Later, By: ByRule, At: at, Files: key}}}
	fresh := func(t *testing.T) string {
		dir := filepath.Join(t.TempDir(), "attention")
		if err := save(dir, "personal", one); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("symlinked file", func(t *testing.T) {
		dir := fresh(t)
		p := filepath.Join(dir, "personal.json")
		other := filepath.Join(t.TempDir(), "elsewhere.json")
		os.Rename(p, other)
		os.Symlink(other, p)
		if _, err := load(dir, "personal"); err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlink: %v", err)
		}
	})
	t.Run("symlinked dir", func(t *testing.T) {
		dir := fresh(t)
		link := filepath.Join(t.TempDir(), "attention")
		os.Symlink(dir, link)
		if _, err := load(link, "personal"); err == nil {
			t.Fatal("a symlinked directory read")
		}
		if err := save(link, "personal", one); err == nil {
			t.Fatal("a symlinked directory written")
		}
	})
	t.Run("loose modes", func(t *testing.T) {
		dir := fresh(t)
		os.Chmod(filepath.Join(dir, "personal.json"), 0o644)
		if _, err := load(dir, "personal"); err == nil {
			t.Fatal("a 0644 file read")
		}
		dir = fresh(t)
		os.Chmod(dir, 0o755)
		if _, err := load(dir, "personal"); err == nil {
			t.Fatal("a 0755 directory read")
		}
	})
	t.Run("oversize", func(t *testing.T) {
		dir := fresh(t)
		p := filepath.Join(dir, "personal.json")
		b, _ := os.ReadFile(p)
		pad := strings.Repeat(" ", MaxFile)
		os.WriteFile(p, append(b, pad...), 0o600)
		if _, err := load(dir, "personal"); err == nil || !strings.Contains(err.Error(), "over") {
			t.Fatalf("oversize: %v", err)
		}
	})
	t.Run("fifo", func(t *testing.T) {
		dir := fresh(t)
		p := filepath.Join(dir, "personal.json")
		os.Remove(p)
		if err := mkfifo(p); err != nil {
			t.Skip(err)
		}
		if _, err := load(dir, "personal"); err == nil {
			t.Fatal("a fifo read")
		}
	})
	if _, err := load(t.TempDir(), "../x"); err == nil {
		t.Fatal("a bad account name read")
	}
}

// A file that doesn't read is an error state, never "no verdicts": the
// pass doesn't run, nothing is written over it, and lists show everything.
func TestCorruptStoreEngine(t *testing.T) {
	f := newFixture(t)
	f.deliver("s1", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	if err := prepareDir(f.dir); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(f.dir, "personal.json")
	corrupt := []byte(`{"version":1,"revision":0,"verdicts":{},"rules":[]}garbage`)
	os.WriteFile(p, corrupt, 0o600)
	e := f.engine(Options{})
	if h := e.Health("personal"); h != HealthStore {
		t.Fatalf("health %s", h)
	}
	f.pass(e)
	if b, _ := os.ReadFile(p); string(b) != string(corrupt) {
		t.Fatalf("a pass wrote over an unreadable file: %s", b)
	}
	if _, err := e.SetUser("personal", []string{"o1@x"}, Never); !errors.Is(err, ErrStore) {
		t.Fatalf("SetUser: %v", err)
	}
	if l := e.Highest("personal", []string{"o1@x"}); l != Today {
		t.Fatalf("highest %s", l)
	}
	// Fixed by hand, the next pass reads it and runs.
	os.WriteFile(p, []byte(`{"version":1,"revision":0,"verdicts":{},"rules":[]}`), 0o600)
	f.pass(e)
	if h := e.Health("personal"); h != HealthOK {
		t.Fatalf("health after the fix: %s", h)
	}
	if _, ok := e.Verdict("personal", "o1@x"); !ok {
		t.Fatal("no pass after the fix")
	}
}

func TestEnums(t *testing.T) {
	for _, s := range []string{"now", "today", "later", "never"} {
		if l, err := ParseLevel(s); err != nil || string(l) != s {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "Now", "urgent", "now "} {
		if _, err := ParseLevel(s); err == nil {
			t.Errorf("level %q accepted", s)
		}
	}
	for _, s := range []string{"", "person", "transactional", "notification", "bulk", "noise"} {
		if k, err := ParseKind(s); err != nil || string(k) != s {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"Person", "spam", "constructor"} {
		if _, err := ParseKind(s); err == nil {
			t.Errorf("kind %q accepted", s)
		}
	}
	for _, s := range []string{"rule", "model", "user"} {
		if _, err := ParseBy(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	if _, err := ParseBy("admin"); err == nil {
		t.Error("by admin accepted")
	}
}

func TestListID(t *testing.T) {
	for in, want := range map[string]string{
		"The team <Team.Example.org>": "team.example.org",
		"<team.example.org>":          "team.example.org",
		"team.example.org":            "team.example.org",
		" x <a.b> ":                   "a.b",
		"<a.b> trailing":              "",
		"<nodot>":                     "",
		"<a..b>":                      "",
		"<a b.c>":                     "",
		"<unterminated.example":       "",
	} {
		if got := listID(in); got != want {
			t.Errorf("listID(%q) = %q, want %q", in, got, want)
		}
	}
}

func mkfifo(p string) error { return syscall.Mkfifo(p, 0o600) }

// A snapshot is one read of an account: sorted, its generation, its
// verdicts, all as of the same moment, and unaffected by later writes. The
// generation is the account's own, and OnHealth hears every health change
// after New, in both directions, including one no verdict changed.
func TestSnapshotAndHealth(t *testing.T) {
	f := newFixture(t)
	f.deliver("s1", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	if err := prepareDir(f.dir); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(f.dir, "personal.json")
	good := []byte(`{"version":1,"revision":0,"verdicts":{},"rules":[]}`)
	os.WriteFile(p, []byte(`garbage`), 0o600)
	synctest.Test(t, func(t *testing.T) {
		heard := make(chan string, 16)
		e := f.engine(Options{OnHealth: func(a string) { heard <- a }})
		hear := func(want bool) {
			t.Helper()
			synctest.Wait() // OnHealth has a goroutine of its own
			if want {
				select {
				case a := <-heard:
					if a != "personal" {
						t.Fatalf("OnHealth(%s)", a)
					}
				default:
					t.Fatal("no OnHealth")
				}
			}
			// And no other, now or from a timer.
			time.Sleep(time.Minute)
			synctest.Wait()
			select {
			case a := <-heard:
				t.Fatalf("OnHealth(%s), want none", a)
			default:
			}
		}
		// The health New finds is where the account starts, not a change:
		// serve hands the server its engine only once New returns.
		hear(false)
		if h := e.Health("personal"); h != HealthStore {
			t.Fatalf("health %s, want %s", h, HealthStore)
		}
		if s := e.Snapshot("personal"); s.Sorted || s.Highest([]string{"o1@x"}) != Today {
			t.Fatalf("unreadable: %+v", s)
		}
		os.WriteFile(p, good, 0o600)
		f.pass(e)
		hear(true)
		s0 := e.Snapshot("personal")
		if !s0.Sorted || s0.Gen == 0 || s0.Highest([]string{"o1@x"}) != Today {
			t.Fatalf("after the pass: %+v %s", s0, s0.Highest([]string{"o1@x"}))
		}
		if _, err := e.SetUser("personal", []string{"o1@x"}, Never); err != nil {
			t.Fatal(err)
		}
		s1 := e.Snapshot("personal")
		if s1.Gen == s0.Gen || s1.Highest([]string{"o1@x"}) != Never || s0.Highest([]string{"o1@x"}) != Today {
			t.Fatalf("a write: gen %d → %d, now %s, before %s", s0.Gen, s1.Gen, s1.Highest([]string{"o1@x"}), s0.Highest([]string{"o1@x"}))
		}
		if s := e.Snapshot("work"); s.Sorted || s.Gen != 0 || s.Highest([]string{"o1@x"}) != Today {
			t.Fatalf("off: %+v", s)
		}
		hear(false)
		// The mail failing to read unsorts the account without a verdict
		// changing, and its recovery sorts it again: both are heard.
		e.mailFailed(context.Background(), e.accts["personal"], errors.New("boom"))
		hear(true)
		if s := e.Snapshot("personal"); s.Sorted || s.Gen != s1.Gen {
			t.Fatalf("mail failed: %+v", s)
		}
		f.pass(e)
		hear(true)
		if s := e.Snapshot("personal"); !s.Sorted || s.Gen != s1.Gen {
			t.Fatalf("recovered: %+v", s)
		}
		f.pass(e)
		hear(false)
		// MakeSnapshot, for fakes.
		m := MakeSnapshot(true, 7, map[string]Level{"a": Later, "b": Never})
		if m.Highest([]string{"a", "b"}) != Later || m.Highest([]string{"b"}) != Never || m.Highest(nil) != Today || m.Highest([]string{"c"}) != Today {
			t.Fatal("MakeSnapshot")
		}
	})
}

// VerifiedSender is true only for the address From names, compared
// lowercased: a verified message from one sender is no verdict for
// another, and that is decided before any lookup.
func TestVerifiedSender(t *testing.T) {
	f := newFixture(t)
	f.deliver("vs", "vs@x", f.sign(f.msg("vs@x", "From: Friend <friend@friend.example>"), "friend.example"))
	files := f.files("vs@x")
	for _, c := range []struct {
		from string
		want bool
	}{
		{"friend@friend.example", true},
		{"Friend@Friend.Example", true},
		{"pal@mail.friend.example", false},
		{"friend@example.org", false},
	} {
		f.lookups()
		got, err := VerifiedSender(context.Background(), f.v, f.nm.Maildir, files, c.from)
		if err != nil || got != c.want {
			t.Errorf("%s: %v %v, want %v", c.from, got, err, c.want)
		}
		if l := f.lookups(); !c.want && len(l) != 0 {
			t.Errorf("%s: looked up %v", c.from, l)
		}
	}
}
