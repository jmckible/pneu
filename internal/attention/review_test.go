package attention

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/testmail"
)

// C1: a verdict is bound to the files it was judged from. A copy added
// under the same Message-ID is judged again; a flag change isn't.
func TestFilesChange(t *testing.T) {
	f := newFixture(t)
	m := f.msg("p1@x", "From: friend@friend.example")
	p := f.deliver("c1", "p1@x", f.sign(m, "friend.example"))
	e := f.engine(Options{})
	f.pass(e)
	before, _ := e.Verdict("personal", "p1@x")
	want(t, "signed", before, KindPerson, Now, true, true)

	// Read: lieer renames the file with a flag. Same file, same verdict.
	if err := os.Rename(p, p+"S"); err != nil {
		t.Fatal(err)
	}
	f.acct.Notmuch(t, "new", "--quiet")
	f.advance(time.Minute)
	f.pass(e)
	if v, _ := e.Verdict("personal", "p1@x"); !v.equal(before) {
		t.Fatalf("a flag change re-judged: %+v", v)
	}

	// An unsigned copy arrives under the same id.
	f.deliver("c1b", "p1@x", m)
	f.pass(e)
	v, _ := e.Verdict("personal", "p1@x")
	want(t, "an unsigned copy added", v, KindNone, Today, false, false)
}

// C4: what is verified is what was classified, from one descriptor: a
// file swapped between the two is not read again.
func TestSameDescriptor(t *testing.T) {
	f := newFixture(t)
	unsigned := f.msg("p1@x", "From: friend@friend.example")
	p := f.deliver("c1", "p1@x", unsigned)
	m, err := readMessage(f.nm.Maildir, f.files("p1@x"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	swap := filepath.Join(filepath.Dir(p), ".swap")
	os.WriteFile(swap, []byte(f.sign(unsigned, "friend.example")), 0o644)
	if err := os.Rename(swap, p); err != nil {
		t.Fatal(err)
	}
	s, err := m.verify(context.Background(), f.v)
	if err != nil || s.From {
		t.Fatalf("verified the swapped-in file: %+v %v", s, err)
	}
}

// C7: the rules' revision is on disk, so a rule made just before a
// restart still re-decides, and so does mail that was out of the inbox
// when it was made.
func TestRuleRevisionPersists(t *testing.T) {
	f := newFixture(t)
	f.deliver("c1", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))
	f.deliver("c2", "p2@x", f.sign(f.msg("p2@x", "From: friend@friend.example"), "friend.example"))
	f.deliver("c3", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	e := f.engine(Options{})
	f.pass(e)
	f.acct.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID("p2@x"))
	f.pass(e)
	p, err := e.Preview(context.Background(), "personal", "p1@x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.CreateRule(p, Later); err != nil {
		t.Fatal(err)
	}
	e.Close()

	e2 := f.engine(Options{})
	f.lookups()
	f.pass(e2)
	v, _ := e2.Verdict("personal", "p1@x")
	// The rule keeps the kind of the verdict it replaced.
	want(t, "after a restart", v, KindPerson, Later, true, false)
	if v.Rev != 1 || !v.Ruled {
		t.Errorf("rev %d ruled %v", v.Rev, v.Ruled)
	}
	// A verdict no rule decided, and that no rule matches, only moves its
	// revision on: no verification.
	if o, _ := e2.Verdict("personal", "o1@x"); o.Rev != 1 || o.Attention != Today {
		t.Errorf("unmatched: %+v", o)
	}
	if l := f.lookups(); len(l) != 0 {
		t.Errorf("looked up %v for a rule that lowers", l)
	}
	f.acct.Notmuch(t, "tag", "+inbox", "--", testmail.QuoteID("p2@x"))
	f.pass(e2)
	v, _ = e2.Verdict("personal", "p2@x")
	want(t, "back in the inbox", v, KindPerson, Later, true, false)
}

// C8: an inverse restores only what its correction installed and is still
// there; a newer correction from another window stays.
func TestUndoKeepsNewer(t *testing.T) {
	f := newFixture(t)
	f.deliver("c1", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))
	e := f.engine(Options{})
	f.pass(e)
	inv1, err := e.SetUser("personal", []string{"p1@x"}, Later)
	if err != nil {
		t.Fatal(err)
	}
	inv2, err := e.SetUser("personal", []string{"p1@x"}, Never)
	if err != nil {
		t.Fatal(err)
	}
	u, err := e.Apply(inv1)
	if err != nil || len(u.Restored) != 0 || strings.Join(u.Kept, ",") != "p1@x" {
		t.Fatalf("stale inverse: %+v %v", u, err)
	}
	if v, _ := e.Verdict("personal", "p1@x"); v.Attention != Never {
		t.Fatalf("a stale inverse overwrote the newer correction: %+v", v)
	}
	if u, err := e.Apply(inv2); err != nil || strings.Join(u.Restored, ",") != "p1@x" {
		t.Fatalf("current inverse: %+v %v", u, err)
	}
	if v, _ := e.Verdict("personal", "p1@x"); v.Attention != Later || v.By != ByUser {
		t.Fatalf("restored %+v", v)
	}

	p, _ := e.Preview(context.Background(), "personal", "p1@x")
	invA, err := e.CreateRule(p, Later)
	if err != nil {
		t.Fatal(err)
	}
	f.advance(time.Second)
	if _, err := e.CreateRule(p, Never); err != nil {
		t.Fatal(err)
	}
	u, err = e.Apply(invA)
	if err != nil || u.Rule || !u.RuleKept {
		t.Fatalf("stale rule inverse: %+v %v", u, err)
	}
	if r := e.accts["personal"].file.Rules; len(r) != 1 || r[0].Attention != Never {
		t.Fatalf("rules %+v", r)
	}
}

// C9: one engine per state directory; the second runs nothing and writes
// nothing.
func TestLock(t *testing.T) {
	f := newFixture(t)
	f.deliver("c1", "o1@x", f.msg("o1@x", "From: shop@shop.example"))
	e1 := f.engine(Options{})
	e2 := f.engine(Options{})
	if h := e2.Health("personal"); h != HealthLocked || e2.On("personal") {
		t.Fatalf("second engine: %s %v", h, e2.On("personal"))
	}
	if _, err := e2.SetUser("personal", []string{"o1@x"}, Never); !errors.Is(err, ErrLocked) {
		t.Fatalf("SetUser: %v", err)
	}
	f.pass(e2)
	if _, err := os.Stat(filepath.Join(f.dir, "personal.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the second engine wrote: %v", err)
	}
	f.pass(e1)
	if _, ok := e1.Verdict("personal", "o1@x"); !ok || e1.Health("personal") != HealthOK {
		t.Fatal("the first engine didn't run")
	}
	e1.Close()
	if e3 := f.engine(Options{}); !e3.On("personal") {
		t.Fatal("the lock wasn't released")
	}
}

// C10: once the rename has happened the disk has the new state, whatever
// the directory fsync says; memory takes it too, so the next write keeps it.
func TestRenamedButNotSynced(t *testing.T) {
	f := newFixture(t)
	e := f.engine(Options{})
	defer func(s func(*os.File) error) { syncDir = s }(syncDir)
	syncDir = func(*os.File) error { return errors.New("EIO") }
	if _, err := e.SetUser("personal", []string{"a@x"}, Never); err != nil {
		t.Fatalf("SetUser: %v", err)
	}
	if h := e.Health("personal"); h != HealthWrite {
		t.Fatalf("health %s", h)
	}
	syncDir = func(d *os.File) error { return d.Sync() }
	if _, err := e.SetUser("personal", []string{"b@x"}, Later); err != nil {
		t.Fatal(err)
	}
	disk, err := load(f.dir, "personal")
	if err != nil || len(disk.Verdicts) != 2 {
		t.Fatalf("disk: %+v %v", disk, err)
	}
	if h := e.Health("personal"); h != HealthOK {
		t.Fatalf("health after a whole write: %s", h)
	}
}

// C11: a verification that failed for now is not a settled "unverified":
// it is tried again with backoff, a bounded number of times, and the count
// survives a restart.
func TestTemporary(t *testing.T) {
	f := newFixture(t)
	f.slow["friend.example"] = true
	f.deliver("c1", "p1@x", f.sign(f.msg("p1@x", "From: friend@friend.example"), "friend.example"))
	e := f.engine(Options{})
	f.pass(e)
	v, _ := e.Verdict("personal", "p1@x")
	want(t, "timed out", v, KindNone, Today, false, false)
	if v.Tries != 1 || !v.Retry.Equal(f.now().Add(5*time.Minute)) || !e.accts["personal"].nextRetry().Equal(v.Retry) {
		t.Fatalf("first failure: %+v", v)
	}
	f.lookups()
	f.pass(e)
	if l := f.lookups(); len(l) != 0 {
		t.Fatalf("retried before due: %v", l)
	}
	f.advance(5 * time.Minute)
	f.pass(e)
	if v, _ = e.Verdict("personal", "p1@x"); v.Tries != 2 || !v.Retry.Equal(f.now().Add(20*time.Minute)) {
		t.Fatalf("second failure: %+v", v)
	}
	// The DNS is back.
	f.slow["friend.example"] = false
	f.advance(20 * time.Minute)
	f.pass(e)
	v, _ = e.Verdict("personal", "p1@x")
	want(t, "recovered", v, KindPerson, Now, true, true)
	if v.Tries != 0 || !v.Retry.IsZero() {
		t.Fatalf("recovered: %+v", v)
	}

	// Never back: MaxTries, then the verdict stands, across a restart.
	f.slow["friend.example"] = true
	f.deliver("c2", "p2@x", f.sign(f.msg("p2@x", "From: friend@friend.example"), "friend.example"))
	for range MaxTries + 2 {
		f.pass(e)
		f.advance(24 * time.Hour)
	}
	v, _ = e.Verdict("personal", "p2@x")
	if v.Tries != MaxTries || !v.Retry.IsZero() || v.Attention != Today {
		t.Fatalf("exhausted: %+v", v)
	}
	e.Close()
	e2 := f.engine(Options{})
	f.lookups()
	f.pass(e2)
	if l := f.lookups(); len(l) != 0 {
		t.Fatalf("a restart retried a settled verdict: %v", l)
	}
}

// C12: at the cap, automatic verdicts make room (those out of the inbox
// first); the user's never do, and when they alone fill it the health
// says so and the pass doesn't keep trying.
func TestCap(t *testing.T) {
	f := newFixture(t)
	defer func(n int) { maxVerdicts = n }(maxVerdicts)
	maxVerdicts = 3
	for i, id := range []string{"o1@x", "o2@x", "o3@x"} {
		f.deliver("c"+string(rune('1'+i)), id, f.msg(id, "From: shop@shop.example"))
	}
	e := f.engine(Options{})
	f.pass(e)
	f.acct.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID("o1@x"))
	f.pass(e)
	f.deliver("c4", "o4@x", f.msg("o4@x", "From: shop@shop.example"))
	f.pass(e)
	if _, ok := e.Verdict("personal", "o4@x"); !ok {
		t.Fatal("new mail not admitted at the cap")
	}
	if _, ok := e.Verdict("personal", "o1@x"); ok {
		t.Fatal("the verdict out of the inbox wasn't the one evicted")
	}
	// A correction that makes room says so: the caller can't name what
	// went. Under the cap it says nothing.
	evicted := 0
	for _, id := range []string{"u1@x", "u2@x", "u3@x"} {
		inv, err := e.SetUser("personal", []string{id}, Never)
		if err != nil {
			t.Fatal(err)
		}
		evicted += inv.Evicted()
	}
	if evicted != 3 {
		t.Fatalf("evictions reported: %d, want 3", evicted)
	}
	if inv, err := e.SetUser("personal", []string{"u1@x"}, Later); err != nil || inv.Evicted() != 0 {
		t.Fatalf("a correction that evicted nothing: %d %v", inv.Evicted(), err)
	}
	if _, err := e.SetUser("personal", []string{"u4@x"}, Never); !errors.Is(err, ErrFull) {
		t.Fatalf("over the cap with user verdicts: %v", err)
	}
	if h := e.Health("personal"); h != HealthFull {
		t.Fatalf("health %s", h)
	}
	for _, id := range []string{"u1@x", "u2@x", "u3@x"} {
		if v, ok := e.Verdict("personal", id); !ok || v.By != ByUser {
			t.Fatalf("a user verdict was evicted: %s", id)
		}
	}
	// No room: the pass judges nothing, so it writes nothing.
	f.deliver("c5", "o5@x", f.msg("o5@x", "From: shop@shop.example"))
	var commits int
	e.beforeCommit = func(string) { commits++ }
	f.pass(e)
	if commits != 0 {
		t.Fatalf("%d commits with no room", commits)
	}
}
