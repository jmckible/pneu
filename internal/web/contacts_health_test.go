package web

import (
	"context"
	"encoding/json"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/contacts"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/google"
	"github.com/jmckible/pneu/internal/google/googletest"
	"github.com/jmckible/pneu/internal/push/state"
)

// C9: contacts health rides the account view (data-accounts, SSE
// `account`, hello) and status.json as its closed enum; absent when off,
// without a holder, or for anything outside the enum. A change alone
// rewrites the status file and sends `account`; it never makes an
// account sick. ContactsChanged sends every account's view.
func TestContactsSurfaces(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	var mu sync.Mutex
	health := map[string]string{"personal": control.ContactsOK, "work": control.ContactsOff}
	f.s.ContactsHealth = func(a string) string {
		mu.Lock()
		defer mu.Unlock()
		return health[a]
	}
	set := func(a, h string) {
		mu.Lock()
		health[a] = h
		mu.Unlock()
	}

	_, body := get(t, f.s, "/")
	m := regexp.MustCompile(`<div id="accounts" data-accounts="([^"]*)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no data-accounts")
	}
	raw := html.UnescapeString(m[1])
	var views []AccountView
	if err := json.Unmarshal([]byte(raw), &views); err != nil {
		t.Fatal(err)
	}
	if views[0].Contacts != control.ContactsOK || views[1].Contacts != "" || strings.Count(raw, `"contacts"`) != 1 {
		t.Fatalf("data-accounts: %s", raw)
	}
	doc := f.s.statusSnapshot(true)
	if doc.Accounts[0].Contacts != control.ContactsOK || doc.Accounts[1].Contacts != "" {
		t.Fatalf("status file: %+v", doc.Accounts)
	}
	if b, _ := json.Marshal(doc.Accounts[1]); strings.Contains(string(b), "contacts") {
		t.Fatalf("an off account carries contacts in status.json: %s", b)
	}

	drain := func() bool {
		select {
		case <-f.s.statusNow:
			return true
		default:
			return false
		}
	}
	c := f.s.Hub.Subscribe()
	defer f.s.Hub.unsubscribe(c)
	f.s.AccountChanged("personal")
	drain()
	nextEvent(t, c, "account")
	f.s.AccountChanged("personal")
	if drain() {
		t.Fatal("rewrote the status file with nothing changed")
	}
	nextEvent(t, c, "account")
	set("personal", control.ContactsConsent)
	f.s.AccountChanged("personal")
	if !drain() {
		t.Fatal("a contacts health change didn't rewrite the status file")
	}
	if ev := nextEvent(t, c, "account"); !strings.Contains(string(ev), `"contacts":"consent"`) {
		t.Fatalf("account event: %s", ev)
	}
	doc = f.s.statusSnapshot(true)
	if Sick(doc.Accounts[0]) || len(FailingAccounts(doc.Accounts)) != 1 {
		t.Fatalf("contacts failing made an account sick: %+v", doc.Accounts)
	}

	// A generation taken: every account's view goes out.
	set("work", control.ContactsFailing)
	f.s.ContactsChanged()
	if !drain() {
		t.Fatal("ContactsChanged didn't rewrite the status file")
	}
	names := []string{}
	for range f.s.Accounts {
		var v AccountView
		json.Unmarshal(nextEvent(t, c, "account"), &v)
		names = append(names, v.Name+" "+v.Contacts)
	}
	if got := strings.Join(names, ","); got != "personal consent,work failing" {
		t.Fatalf("ContactsChanged sent %q", got)
	}
	_, h := f.s.subscribe()
	if h.Accounts[1].Contacts != control.ContactsFailing {
		t.Fatalf("hello: %+v", h.Accounts[1])
	}

	// Only the enum: anything else, off included, is absent.
	for _, bad := range []string{"", control.ContactsOff, "OK", "<b>x</b>"} {
		set("personal", bad)
		if v := f.s.accountViews(); v[0].Contacts != "" {
			t.Fatalf("%q reached the view as %q", bad, v[0].Contacts)
		}
	}
	f.s.ContactsHealth = nil
	if v := f.s.accountViews(); v[0].Contacts != "" || v[1].Contacts != "" {
		t.Fatal("contacts without a holder")
	}
}

// C9 through the daemon's own wiring (WireContacts): a real book and
// holder on the fake Google, contacts.json on disk and the status writer
// running. A pass that moves personal's health sends `account` and
// rewrites status.json; a value outside the enum where the holder's
// answer should be reaches neither, nor the page; a refused file makes
// personal, an account that isn't otherwise sick, failing, and still not
// sick.
func TestContactsWired(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	g := googletest.New(t)
	email := f.env.Accounts[0].Email
	grant := (&avatarFixture{t: t, g: g}).grant(email)
	g.SetConnections(email, googletest.Contact("Ada Example", "ada@signed.example"))

	store := state.Store{Dir: state.Dir(filepath.Join(t.TempDir(), "pneu"))}
	lock := func() *state.Locked {
		t.Helper()
		l, err := store.Lock(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := lock()
	if _, err := l.WriteClient([]byte(`{"installed":{"client_id":"` + g.ClientID + `","client_secret":"` + g.Secret + `","project_id":"pneu-push-123"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Update(func(sf *state.File) error {
		sf.Project, sf.Install, sf.Client = "pneu-push-123", "0123456789abcdef", g.ClientID
		sf.Owner = state.Owner{Sub: "1", Email: "owner@example.com", Refresh: "1//o", Granted: g.Clock.Now()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := l.UpdateContacts(g.ClientID, func(c *state.Contacts) error {
		c.Accounts["personal"] = grant
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	l.Unlock()

	quiet := func(string, ...any) {}
	book, ch := f.s.WireContacts(
		contacts.BookOptions{API: g.API(), CacheRoot: filepath.Join(t.TempDir(), "contacts"), Clock: g.Clock,
			Jitter: func() time.Duration { return 0 }, Logf: quiet},
		contacts.Options{Store: store, Logf: quiet})
	t.Cleanup(book.Stop)
	if f.s.Contacts != book {
		t.Fatal("WireContacts didn't give the server its book")
	}
	// The holder's answer, or one outside the enum in its place.
	var bad atomic.Bool
	wired := f.s.ContactsHealth
	f.s.ContactsHealth = func(a string) string {
		if bad.Load() {
			return "<b>x</b>"
		}
		return wired(a)
	}

	path := filepath.Join(t.TempDir(), "status.json")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.s.RunStatus(ctx, path); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	c := f.s.Hub.Subscribe()
	defer f.s.Hub.unsubscribe(c)

	// account waits for personal's next `account` event that ok accepts.
	account := func(ok func(v AccountView, raw string) bool) {
		t.Helper()
		for {
			raw := nextEvent(t, c, "account")
			var v AccountView
			if json.Unmarshal(raw, &v) == nil && v.Name == "personal" && ok(v, string(raw)) {
				return
			}
		}
	}
	// status waits for status.json to satisfy ok.
	status := func(what string, ok func(d StatusDoc, raw string) bool) StatusDoc {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			b, _ := os.ReadFile(path)
			var d StatusDoc
			if json.Unmarshal(b, &d) == nil && len(d.Accounts) == 2 && ok(d, string(b)) {
				return d
			}
			if time.Now().After(deadline) {
				t.Fatalf("status.json never showed %s:\n%s", what, b)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	has := func(h string) func(AccountView, string) bool {
		return func(v AccountView, _ string) bool { return v.Contacts == h }
	}
	shows := func(h string) func(StatusDoc, string) bool {
		return func(d StatusDoc, _ string) bool { return d.Accounts[0].Contacts == h }
	}
	// pass lets personal's worker run its next pass.
	pass := func() {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for g.Clock.Waiters() == 0 {
			if time.Now().After(deadline) {
				t.Fatal("no worker waiting")
			}
			time.Sleep(time.Millisecond)
		}
		g.Clock.Advance(contacts.Every)
	}

	ch.Start()
	account(has(control.ContactsOK))
	d := status("ok", shows(control.ContactsOK))
	if b, _ := json.Marshal(d.Accounts[1]); strings.Contains(string(b), "contacts") {
		t.Fatalf("work, off, carries contacts: %s", b)
	}

	// The book's pass moves the health.
	g.FailCode(google.OpConnections, google.CodeTooMany, 1)
	pass()
	account(has(control.ContactsTooMany))
	status("too-many", shows(control.ContactsTooMany))

	// A pass moves it again, to a value outside the enum: dropped
	// everywhere, the rest of the view kept.
	bad.Store(true)
	pass()
	account(func(v AccountView, raw string) bool {
		if strings.Contains(raw, "<b>") || strings.Contains(raw, `\u003cb`) {
			t.Fatalf("account event: %s", raw)
		}
		return !strings.Contains(raw, `"contacts"`) && v.LastSync != nil
	})
	status("contacts dropped", func(d StatusDoc, raw string) bool {
		if strings.Contains(raw, "<b>") || strings.Contains(raw, `\u003cb`) {
			t.Fatalf("status.json: %s", raw)
		}
		return d.Accounts[0].Contacts == "" && d.Accounts[0].Name == "personal"
	})
	if h := book.Health("personal"); h != control.ContactsOK {
		t.Fatalf("the book's health %q", h)
	}
	if _, body := get(t, f.s, "/"); strings.Contains(body, "&lt;b&gt;x") || strings.Contains(body, `\u003cb\u003ex`) {
		t.Fatal("the page carries the bad value")
	}
	bad.Store(false)

	// A refused file: every account failing, personal not sick.
	l = lock()
	if _, err := l.Update(func(sf *state.File) error { sf.Client = "999-other.apps.googleusercontent.com"; return nil }); err != nil {
		t.Fatal(err)
	}
	l.Unlock()
	if r, err := ch.Reload(snap.Generation, snap.Hash); err != nil || r != control.ReloadMismatch {
		t.Fatal(r, err)
	}
	account(has(control.ContactsFailing))
	d = status("failing", shows(control.ContactsFailing))
	if Sick(d.Accounts[0]) || !slices.Equal(FailingAccounts(d.Accounts), []string{"work"}) {
		t.Fatalf("contacts failing made personal sick: %+v", d.Accounts)
	}
}
