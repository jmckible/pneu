package attention

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmail"
)

// docs/phone.md "What buzzes": the verdicts that buzz, by the code's names.
func TestBuzzes(t *testing.T) {
	at := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	base := Verdict{Kind: KindPerson, Attention: Now, By: ByRule, Final: true, Verified: true, At: at, Arrived: at}
	with := func(f func(*Verdict)) Verdict {
		v := base
		f(&v)
		return v
	}
	for _, c := range []struct {
		name string
		v    Verdict
		want bool
	}{
		{"a known correspondent's arrival", base, true},
		{"the user's rule", with(func(v *Verdict) { v.Kind, v.Ruled = KindNone, true }), true},
		{"a GitHub notice for a named owner", with(func(v *Verdict) { v.Kind = KindNotification }), true},
		{"no arrival", with(func(v *Verdict) { v.Arrived = time.Time{} }), false},
		{"unverified", with(func(v *Verdict) { v.Verified = false }), false},
		{"today", with(func(v *Verdict) { v.Attention = Today }), false},
		{"a correction to now", with(func(v *Verdict) { v.By = ByUser }), false},
		{"a model's", with(func(v *Verdict) { v.By = ByModel }), false},
		{"kept", with(func(v *Verdict) { v.Kept = true }), false},
		{"out of the inbox", with(func(v *Verdict) { v.Out = at }), false},
	} {
		if got := c.v.Buzzes(); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// OnBuzz names exactly the messages a pass gives a first verdict that
// buzzes, once each: not the same pass again, a correction, a rule made
// afterwards, a restart, quiet mail, read mail or mail from before.
func TestOnBuzz(t *testing.T) {
	f := newFixture(t)
	var mu sync.Mutex
	var got []string
	o := Options{OnBuzz: func(account string, ids []string) {
		mu.Lock()
		defer mu.Unlock()
		if account != "personal" {
			t.Errorf("account %q", account)
		}
		got = append(got, ids...)
	}}
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		g := got
		got = nil
		slices.Sort(g)
		return g
	}
	ctx := context.Background()
	f.deliver("b0", "boss0@x", f.sign(f.msg("boss0@x", "From: boss@example.org"), "example.org"))
	e := f.started(o)
	p, err := e.Preview(ctx, "personal", "boss0@x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.CreateRule(p, Now); err != nil {
		t.Fatal(err)
	}
	f.arrive("k1", "k1@x", f.sign(f.msg("k1@x", "From: friend@friend.example"), "friend.example"), time.Minute)
	f.arrive("k2", "k2@x", f.msg("k2@x", "From: friend@friend.example"), time.Minute)
	f.arrive("r1", "r1@x", f.sign(f.msg("r1@x", "From: boss@example.org"), "example.org"), time.Minute)
	f.arrive("s1", "s1@x", f.sign(f.msg("s1@x", "From: stranger@news.example"), "news.example"), time.Minute)
	f.arrive("k3", "k3@x", f.sign(f.msg("k3@x", "From: friend@friend.example"), "friend.example"), time.Minute)
	f.acct.Notmuch(t, "tag", "-unread", "--", testmail.QuoteID("k3@x"))
	f.deliver("k4", "k4@x", f.sign(f.msg("k4@x", "From: friend@friend.example"), "friend.example"))
	f.arrive("k5", "k5@x", f.sign(f.msg("k5@x", "From: friend@friend.example"), "friend.example"), time.Minute)
	e.Quiet("personal", []string{"k5@x"})
	f.pass(e)
	if g := take(); !slices.Equal(g, []string{"k1@x", "r1@x"}) {
		t.Fatalf("buzzed %q", g)
	}
	for _, id := range []string{"k2@x", "s1@x", "k3@x", "k4@x", "k5@x"} {
		if v, _ := e.Verdict("personal", id); v.Buzzes() {
			t.Errorf("%s buzzes: %+v", id, v)
		}
	}
	f.pass(e)
	// A correction to now, and a rule made afterwards that raises a
	// message that arrived, are the user's: neither buzzes.
	if _, err := e.SetUser("personal", []string{"k2@x"}, Now); err != nil {
		t.Fatal(err)
	}
	p, err = e.Preview(ctx, "personal", "s1@x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.CreateRule(p, Now); err != nil {
		t.Fatal(err)
	}
	f.pass(e)
	if g := take(); len(g) != 0 {
		t.Fatalf("after: %q", g)
	}
	if v, _ := e.Verdict("personal", "s1@x"); v.Attention != Now || !v.Ruled {
		t.Fatalf("the rule didn't decide: %+v", v)
	}
	// A restart: what arrived keeps its arrival, and nothing buzzes, not
	// even mail Gmail took a moment before it that is judged after it
	// (a restart's catch-up).
	f.arrive("k6", "k6@x", f.sign(f.msg("k6@x", "From: friend@friend.example"), "friend.example"), 30*time.Second)
	e.Close()
	e2 := f.engine(o)
	f.advance(time.Minute)
	f.pass(e2)
	if g := take(); len(g) != 0 {
		t.Fatalf("after a restart: %q", g)
	}
	if v, _ := e2.Verdict("personal", "k1@x"); !v.Buzzes() {
		t.Fatalf("k1 lost its arrival: %+v", v)
	}
	if v, ok := e2.Verdict("personal", "k6@x"); !ok || v.Attention != Now || v.Buzzes() {
		t.Fatalf("the catch-up: %+v %v", v, ok)
	}
}

// BuzzCheck, the phone's check at the send: the verdict buzzes, judged
// from exactly the files the database has now, under the rules as they
// stand; another set of files under the Message-ID, or a rule change the
// pass hasn't caught up with, loses the buzz.
func TestBuzzCheck(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.deliver("b0", "boss0@x", f.sign(f.msg("boss0@x", "From: boss@example.org"), "example.org"))
	e := f.started(Options{})
	f.arrive("k1", "k1@x", f.sign(f.msg("k1@x", "From: friend@friend.example"), "friend.example"), time.Minute)
	f.arrive("k2", "k2@x", f.msg("k2@x", "From: friend@friend.example"), time.Minute)
	f.pass(e)
	files := f.files("k1@x")
	if e.BuzzCheck("personal", "k2@x", f.files("k2@x")) {
		t.Fatal("k2, unverified, passed")
	}
	if !e.BuzzCheck("personal", "k1@x", files) {
		t.Fatalf("k1: %+v", files)
	}
	for name, c := range map[string]struct {
		account, id string
		files       []string
	}{
		"another file":    {"personal", "k1@x", append(slices.Clone(files), "/elsewhere/cur/other:2,")},
		"no files":        {"personal", "k1@x", nil},
		"no verdict":      {"personal", "nope@x", files},
		"another account": {"work", "k1@x", files},
	} {
		if e.BuzzCheck(c.account, c.id, c.files) {
			t.Errorf("%s: passed", name)
		}
	}
	p, err := e.Preview(ctx, "personal", "boss0@x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.CreateRule(p, Later); err != nil {
		t.Fatal(err)
	}
	if e.BuzzCheck("personal", "k1@x", files) {
		t.Fatal("passed under the rules before a change")
	}
	f.pass(e)
	if !e.BuzzCheck("personal", "k1@x", files) {
		v, _ := e.Verdict("personal", "k1@x")
		t.Fatalf("decided again under the new rules: %+v", v)
	}
	a := e.accts["personal"]
	a.mu.Lock()
	a.mailErr = true
	a.mu.Unlock()
	if e.BuzzCheck("personal", "k1@x", files) {
		t.Fatal("passed with the account unhealthy")
	}
}
