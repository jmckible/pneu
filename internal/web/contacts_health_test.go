package web

import (
	"encoding/json"
	"html"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/jmckible/pneu/internal/control"
)

// C9: contacts health rides the account view (data-accounts, SSE
// `account`, hello) and status.json as its closed enum; absent when off,
// without a holder, or for anything outside the enum. A change alone
// rewrites the status file and sends `account`; it never makes an
// account sick. ContactsChanged sends every account's view.
func TestContactsSurfaces(t *testing.T) {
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
