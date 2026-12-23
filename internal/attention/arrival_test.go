package attention

import (
	"context"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/attention/model"
	"github.com/jmckible/pneu/internal/testmail"
)

// docs/attention.md "As built: arrival".

// touch sets a message file's modification time, as lieer sets it from
// Gmail's internalDate.
func (f *fixture) touch(p string, t time.Time) {
	f.t.Helper()
	if err := os.Chtimes(p, t, t); err != nil {
		f.t.Fatal(err)
	}
}

// arrive delivers a message whose file is age old by the fixture's clock.
func (f *fixture) arrive(name, id, msg string, age time.Duration) string {
	f.t.Helper()
	p := f.deliver(name, id, msg)
	f.touch(p, f.now().Add(-age))
	return p
}

func (f *fixture) shop(id string) string { return f.msg(id, "From: shop@shop.example") }

func (f *fixture) inbox(id string, in bool) {
	f.t.Helper()
	op := "-inbox"
	if in {
		op = "+inbox"
	}
	f.acct.Notmuch(f.t, "tag", op, "--", testmail.QuoteID(id))
}

// started is an engine an hour after its start, so mail delivered now is
// after its cutoff.
func (f *fixture) started(o Options) *Engine {
	f.t.Helper()
	e := f.engine(o)
	f.advance(time.Hour)
	return e
}

// arrived is the message's verdict's arrival, failing the test when it has
// no verdict.
func arrived(t *testing.T, e *Engine, id string) time.Time {
	t.Helper()
	v, ok := e.Verdict("personal", id)
	if !ok {
		t.Fatalf("%s: no verdict", id)
	}
	return v.Arrived
}

func noArrival(t *testing.T, e *Engine, what, id string) {
	t.Helper()
	if at := arrived(t, e, id); !at.IsZero() {
		t.Errorf("%s: %s arrived at %v", what, id, at)
	}
}

func quieted(e *Engine, id string) bool {
	return e.accts["personal"].quiet.holds(id, e.now())
}

// The cutoff is the engine's start: mail Gmail had before this process
// started never arrives (a restart's catch-up, mail that came while pneu
// was down, an account just turned on), mail after it does.
func TestArrivalCutoff(t *testing.T) {
	f := newFixture(t)
	f.arrive("b1", "b1@x", f.shop("b1@x"), time.Minute)
	e := f.engine(Options{})
	start := f.now()
	f.advance(5 * time.Minute)
	f.arrive("b2", "b2@x", f.shop("b2@x"), 2*time.Minute)
	f.pass(e)
	noArrival(t, e, "Gmail had it before the start", "b1@x")
	if at := arrived(t, e, "b2@x"); !at.Equal(start.Add(3 * time.Minute)) {
		t.Fatalf("after the start: arrived %v", at)
	}
	if disk, _ := load(f.dir, "personal"); !disk.Verdicts["b2@x"].Arrived.Equal(start.Add(3 * time.Minute)) {
		t.Fatalf("arrival on disk: %+v", disk.Verdicts["b2@x"])
	}

	// A restart's catch-up: received while pneu was down.
	e.Close()
	f.advance(time.Minute)
	f.arrive("b3", "b3@x", f.shop("b3@x"), 30*time.Second)
	e = f.engine(Options{})
	f.advance(time.Minute)
	f.arrive("b4", "b4@x", f.shop("b4@x"), 30*time.Second)
	f.pass(e)
	noArrival(t, e, "a restart's catch-up", "b3@x")
	if arrived(t, e, "b4@x").IsZero() {
		t.Error("after the restart: no arrival")
	}
	if !arrived(t, e, "b2@x").Equal(start.Add(3 * time.Minute)) {
		t.Error("an arrival changed across a restart")
	}
}

// S1: attention off (no engine for the account) when mail is returned to
// the inbox; turned on, which takes a restart, the mail is before the
// cutoff.
func TestArrivalOffThenOn(t *testing.T) {
	f := newFixture(t)
	off := New(Options{Dir: f.dir, Own: []string{"robin@hale.example"}, Verifier: f.v, Now: f.now})
	f.arrive("o1", "o1@x", f.shop("o1@x"), time.Minute)
	f.inbox("o1@x", false)
	off.Quiet("personal", []string{"o1@x"})
	f.inbox("o1@x", true)
	off.Close()
	f.advance(time.Minute)
	e := f.engine(Options{})
	f.advance(time.Minute)
	f.arrive("o2", "o2@x", f.shop("o2@x"), 30*time.Second)
	f.pass(e)
	noArrival(t, e, "returned while off", "o1@x")
	if arrived(t, e, "o2@x").IsZero() {
		t.Fatal("new mail beside it: no arrival")
	}
}

// S7: the clock behind the engine's start at planning records no arrival,
// even when it has moved on by the time the message is decided (only that
// guard excludes it then).
func TestArrivalClockBehind(t *testing.T) {
	f := newFixture(t)
	e := f.engine(Options{})
	start := f.now()
	f.advance(-10 * time.Minute)
	f.arrive("c1", "c1@x", f.shop("c1@x"), -11*time.Minute) // a minute after the start
	f.mail.onSent = func() {
		f.mail.onSent = nil
		f.advance(12 * time.Minute)
	}
	f.pass(e)
	if !f.now().Equal(start.Add(2 * time.Minute)) {
		t.Fatalf("the clock didn't move while deciding: %v", f.now())
	}
	noArrival(t, e, "the clock behind the start", "c1@x")

	// Behind it again by the commit, though not at planning or deciding.
	f.arrive("c2", "c2@x", f.shop("c2@x"), 30*time.Second)
	e.beforeCommit = func(string) {
		e.beforeCommit = nil
		f.advance(-time.Hour)
	}
	f.pass(e)
	noArrival(t, e, "the clock behind the start at the commit", "c2@x")
}

// An id made quiet while a pass decides it loses the mark at the commit;
// one whose quiet ran out while it was decided was excluded at planning.
func TestArrivalQuietRace(t *testing.T) {
	f := newFixture(t)
	e := f.started(Options{})
	f.arrive("r1", "r1@x", f.shop("r1@x"), time.Minute)
	e.beforeCommit = func(string) {
		e.beforeCommit = nil
		e.Quiet("personal", []string{"r1@x"})
	}
	f.pass(e)
	noArrival(t, e, "quiet by the commit", "r1@x")

	e.Quiet("personal", []string{"r2@x"})
	f.advance(QuietFor - time.Second)
	f.arrive("r2", "r2@x", f.shop("r2@x"), time.Second)
	e.Kick("personal") // the sent set is read again, as the pass decides
	<-e.accts["personal"].kick
	f.mail.onSent = func() {
		f.mail.onSent = nil
		f.advance(2 * time.Second)
	}
	f.pass(e)
	if quieted(e, "r2@x") {
		t.Fatal("still quiet at the commit")
	}
	noArrival(t, e, "quiet at planning", "r2@x")
}

// A copy Gmail had before the engine started, found by a re-decision,
// removes the mark, though it is within the window of it.
func TestArrivalCopyBeforeStart(t *testing.T) {
	f := newFixture(t)
	e := f.engine(Options{})
	f.advance(10 * time.Minute)
	msg := f.shop("s1@x")
	f.arrive("s1a", "s1@x", msg, time.Minute)
	f.pass(e)
	if arrived(t, e, "s1@x").IsZero() {
		t.Fatal("no arrival")
	}
	f.arrive("s1b", "s1@x", msg, 15*time.Minute)
	f.pass(e)
	noArrival(t, e, "a copy from before the start", "s1@x")
}

// An arrival is the file's time, by the engine's clock (a year from the
// wall clock here), within the half hour before the pass; not older, not
// in the future.
func TestArrivalWindow(t *testing.T) {
	f := newFixture(t)
	f.advance(365 * 24 * time.Hour)
	e := f.started(Options{})
	f.arrive("w1", "w1@x", f.shop("w1@x"), 5*time.Minute)
	f.arrive("w2", "w2@x", f.shop("w2@x"), ArrivalWindow)
	f.arrive("w3", "w3@x", f.shop("w3@x"), ArrivalWindow+time.Second)
	f.arrive("w4", "w4@x", f.shop("w4@x"), -time.Minute)
	f.pass(e)
	if at := arrived(t, e, "w1@x"); !at.Equal(f.now().Add(-5 * time.Minute)) {
		t.Errorf("within the window: %v", at)
	}
	if arrived(t, e, "w2@x").IsZero() {
		t.Error("at the window's edge: no arrival")
	}
	noArrival(t, e, "outside the window", "w3@x")
	noArrival(t, e, "a file time in the future", "w4@x")
}

// A file that doesn't stat, or a message with more files than were
// opened, is not an arrival, however new its other files.
func TestArrivalNoStat(t *testing.T) {
	f := newFixture(t)
	msg := f.shop("s1@x")
	f.arrive("s1a", "s1@x", msg, time.Minute)
	f.arrive("s1b", "s1@x", msg, time.Minute)
	m, err := readMessage(f.nm.Maildir, f.files("s1@x"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.close()
	cutoff := f.now().Add(-time.Hour)
	if m.arrival(2, cutoff, f.now()).IsZero() {
		t.Fatal("open files: no arrival")
	}
	if !m.arrival(3, cutoff, f.now()).IsZero() {
		t.Error("more files than opened: arrived")
	}
	m.copies[0].f.Close()
	if !m.arrival(2, cutoff, f.now()).IsZero() {
		t.Error("a file that doesn't stat: arrived")
	}
}

// Two files for one message: the oldest decides.
func TestArrivalTwoFiles(t *testing.T) {
	f := newFixture(t)
	e := f.started(Options{})
	old := f.shop("t1@x")
	f.arrive("t1a", "t1@x", old, 45*time.Minute)
	f.arrive("t1b", "t1@x", old, time.Minute)
	both := f.shop("t2@x")
	f.arrive("t2a", "t2@x", both, time.Minute)
	f.arrive("t2b", "t2@x", both, 3*time.Minute)
	f.pass(e)
	noArrival(t, e, "one file old", "t1@x")
	if at := arrived(t, e, "t2@x"); !at.Equal(f.now().Add(-3 * time.Minute)) {
		t.Errorf("both new: arrived %v, want the older", at)
	}
}

// Only unread mail arrives: mail read at first judgement is kept, and
// never an arrival, even if it is unread again by the time the pass
// would look at it again.
func TestArrivalRead(t *testing.T) {
	f := newFixture(t)
	e := f.started(Options{})
	f.arrive("k1", "k1@x", f.shop("k1@x"), time.Minute)
	f.read("k1@x")
	f.mail.onIDs = func() {
		f.mail.onIDs = nil
		f.acct.Notmuch(t, "tag", "+unread", "--", testmail.QuoteID("k1@x"))
	}
	f.pass(e)
	f.mail.onIDs = nil
	if v, _ := e.Verdict("personal", "k1@x"); !v.Kept || !v.Arrived.IsZero() {
		t.Fatalf("read at first sight: %+v", v)
	}
}

// A verdict dropped within the hour of its making makes its id quiet: an
// undo that removes a correction, eviction at the cap. Mail coming back is
// then not new, and an arrival is never recorded twice. One made over an
// hour before isn't listed.
func TestArrivalDropped(t *testing.T) {
	f := newFixture(t)
	defer func(n int) { maxVerdicts = n }(maxVerdicts)
	maxVerdicts = 3
	e := f.started(Options{})

	f.arrive("u1", "u1@x", f.shop("u1@x"), time.Minute)
	inv, err := e.SetUser("personal", []string{"u1@x"}, Later)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Apply(inv); err != nil {
		t.Fatal(err)
	}
	if !quieted(e, "u1@x") {
		t.Fatal("an undone correction's id isn't quiet")
	}
	f.pass(e)
	noArrival(t, e, "a correction undone", "u1@x")

	f.inbox("u1@x", false)
	f.arrive("r1", "r1@x", f.shop("r1@x"), time.Minute)
	f.pass(e)
	if arrived(t, e, "r1@x").IsZero() {
		t.Fatal("no arrival")
	}
	f.inbox("r1@x", false)
	for _, id := range []string{"r2@x", "r3@x", "r4@x"} {
		f.deliver(strings.TrimSuffix(id, "@x"), id, f.shop(id))
	}
	f.pass(e)
	if _, ok := e.Verdict("personal", "r1@x"); ok || !quieted(e, "r1@x") {
		t.Fatalf("evicted %v, quiet %v", !ok, quieted(e, "r1@x"))
	}
	f.inbox("r4@x", false)
	f.pass(e)
	f.inbox("r1@x", true) // back, by Gmail
	f.pass(e)
	noArrival(t, e, "back after eviction", "r1@x")

	// A verdict made over an hour ago, dropped, isn't listed.
	f.advance(QuietFor)
	f.inbox("r1@x", false)
	f.pass(e)
	f.advance(KeepOut)
	f.pass(e)
	if _, ok := e.Verdict("personal", "r1@x"); ok || quieted(e, "r1@x") {
		t.Fatalf("pruned %v, quiet %v", !ok, quieted(e, "r1@x"))
	}
}

// Mail pneu returns to the inbox (an undone archive of mail no pass had
// judged) is quiet: not an arrival. An id is quiet for exactly QuietFor.
func TestArrivalQuietInbox(t *testing.T) {
	f := newFixture(t)
	e := f.started(Options{})
	f.arrive("q1", "q1@x", f.shop("q1@x"), time.Minute)
	f.arrive("q2", "q2@x", f.shop("q2@x"), time.Minute)
	f.inbox("q1@x", false)
	e.Quiet("personal", []string{"q1@x"})
	f.inbox("q1@x", true)
	f.pass(e)
	noArrival(t, e, "an undone archive", "q1@x")
	if arrived(t, e, "q2@x").IsZero() {
		t.Fatal("new mail beside it: no arrival")
	}

	// Expiry: still quiet a second before the hour, not at it.
	e.Quiet("personal", []string{"qa@x", "qb@x"})
	f.advance(QuietFor - time.Second)
	f.arrive("qa", "qa@x", f.shop("qa@x"), time.Second)
	f.pass(e)
	noArrival(t, e, "a second before the hour", "qa@x")
	f.advance(time.Second)
	f.arrive("qb", "qb@x", f.shop("qb@x"), time.Second)
	f.pass(e)
	if arrived(t, e, "qb@x").IsZero() {
		t.Fatal("no arrival at the hour")
	}
	e.Quiet("work", []string{"q2@x"}) // attention off: nothing to do
}

// A full list drops nothing: arrivals stop for exactly QuietFor.
func TestArrivalQuietFull(t *testing.T) {
	f := newFixture(t)
	defer func(n int) { maxQuiet = n }(maxQuiet)
	maxQuiet = 2
	e := f.started(Options{})
	e.Quiet("personal", []string{"qa@x", "qb@x", "qc@x"})
	q := &e.accts["personal"].quiet
	if len(q.ids) != 2 || !q.until.Equal(f.now().Add(QuietFor)) {
		t.Fatalf("the list %v until %v", q.ids, q.until)
	}
	f.advance(QuietFor - time.Second)
	f.arrive("f1", "f1@x", f.shop("f1@x"), time.Second)
	f.pass(e)
	noArrival(t, e, "a second before the hour", "f1@x")
	f.advance(time.Second)
	f.arrive("f2", "f2@x", f.shop("f2@x"), time.Second)
	f.pass(e)
	if arrived(t, e, "f2@x").IsZero() {
		t.Fatal("no arrival once the hour was over")
	}
}

// S3: Quiet is on the tag path, and never waits on the verdict store: with
// the store's mutex held throughout, it is back with no time passed on a
// bubble's clock. A Quiet that took the mutex outright would stop that
// clock and never return, so a goroutine outside looks for one parked
// there, and lets it go.
func TestArrivalQuietNoWait(t *testing.T) {
	f := newFixture(t)
	e := f.engine(Options{})
	a := e.accts["personal"]
	a.mu.Lock()
	unlock := sync.OnceFunc(a.mu.Unlock)
	defer unlock()
	back, looked := make(chan struct{}), make(chan bool)
	go func() {
		for {
			select {
			case <-back:
				looked <- false
				return
			case <-time.After(time.Millisecond):
			}
			if quietParked() {
				unlock()
				looked <- true
				return
			}
		}
	}()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		e.Quiet("personal", []string{"n1@x"})
		if d := time.Since(start); d != 0 {
			t.Errorf("Quiet waited %v on the bubble's clock", d)
		}
	})
	close(back)
	if <-looked {
		t.Error("Quiet waited on a mutex, with the store's held")
	}
}

// quietParked says whether a goroutine is parked on a mutex in Quiet, whose
// own, the quiet list's, nothing else takes here.
func quietParked() bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	for g := range strings.SplitSeq(string(buf), "\n\n") {
		if head, trace, _ := strings.Cut(g, "\n"); strings.Contains(head, "[sync.Mutex.Lock") && strings.Contains(trace, ".(*Engine).Quiet(") {
			return true
		}
	}
	return false
}

// R6, S2: before a commit that records an arrival, notmuch is asked
// again: a message read, archived, or with its files changed meanwhile
// commits without the mark. A change after that lookup is caught by the
// next re-decision, which may only remove the mark.
func TestArrivalRecheck(t *testing.T) {
	f := newFixture(t)
	e := f.started(Options{})
	msg := f.shop("c1@x")
	f.arrive("c1a", "c1@x", msg, time.Minute)
	f.arrive("c2", "c2@x", f.shop("c2@x"), time.Minute)
	f.arrive("c3", "c3@x", f.shop("c3@x"), time.Minute)
	f.arrive("c4", "c4@x", f.shop("c4@x"), time.Minute)
	f.mail.onIDs = func() {
		f.mail.onIDs = nil
		f.arrive("c1b", "c1@x", msg, 2*time.Hour)
		f.read("c3@x")
		f.inbox("c4@x", false)
	}
	f.pass(e)
	noArrival(t, e, "a copy added before the lookup", "c1@x")
	noArrival(t, e, "read before the lookup", "c3@x")
	noArrival(t, e, "archived before the lookup", "c4@x")
	if arrived(t, e, "c2@x").IsZero() {
		t.Fatal("the rest lost their arrivals")
	}

	// After the lookup: an older copy, Gmail's before the start.
	m5 := f.shop("c5@x")
	f.arrive("c5a", "c5@x", m5, time.Minute)
	e.beforeCommit = func(string) {
		e.beforeCommit = nil
		f.arrive("c5b", "c5@x", m5, 2*time.Hour)
	}
	f.pass(e)
	if arrived(t, e, "c5@x").IsZero() {
		t.Fatal("the copy came after the lookup: the mark should stand until the next pass")
	}
	f.pass(e)
	noArrival(t, e, "an older copy before the start", "c5@x")

	// After the start, but more than the window older than the mark; and
	// one within it, which stands.
	m6, m7 := f.shop("c6@x"), f.shop("c7@x")
	f.arrive("c6a", "c6@x", m6, time.Minute)
	f.arrive("c7a", "c7@x", m7, time.Minute)
	f.pass(e)
	at7 := arrived(t, e, "c7@x")
	if arrived(t, e, "c6@x").IsZero() || at7.IsZero() {
		t.Fatal("no arrivals")
	}
	f.arrive("c6b", "c6@x", m6, time.Minute+ArrivalWindow+time.Second)
	f.arrive("c7b", "c7@x", m7, time.Minute+ArrivalWindow)
	f.pass(e)
	noArrival(t, e, "a copy older than the window", "c6@x")
	if !arrived(t, e, "c7@x").Equal(at7) {
		t.Error("a copy within the window removed the mark")
	}
}

// R9: a verdict write that fails on the drop path changes no verdict in
// memory, and no arrival follows.
func TestArrivalFailedWrite(t *testing.T) {
	f := newFixture(t)
	e := f.started(Options{})
	a := e.accts["personal"]
	broken := func(b bool) {
		mode := os.FileMode(0o700)
		if b {
			mode = 0o500
		}
		if err := os.Chmod(f.dir, mode); err != nil {
			t.Fatal(err)
		}
	}
	f.arrive("d1", "d1@x", f.shop("d1@x"), time.Minute)
	inv, err := e.SetUser("personal", []string{"d1@x"}, Later)
	if err != nil {
		t.Fatal(err)
	}
	before, gen := a.file.Verdicts["d1@x"], a.gen
	broken(true)
	defer broken(false)
	if _, err := e.Apply(inv); err == nil {
		t.Fatal("the undo wrote")
	}
	if v := a.file.Verdicts["d1@x"]; !v.equal(before) || a.gen != gen {
		t.Fatalf("memory changed: %+v", v)
	}
	f.pass(e)
	noArrival(t, e, "the undo that failed", "d1@x")
	broken(false)
	if _, err := e.Apply(inv); err != nil {
		t.Fatal(err)
	}
	f.pass(e)
	noArrival(t, e, "the undo, written the second time", "d1@x")
}

// A model's answer, a re-decision, a rule and the user's verdict keep an
// arrival; none adds one where there was none.
func TestArrivalCarried(t *testing.T) {
	f := newFixture(t)
	fm := &fakeModel{answer: model.Answer{Kind: "noise", Attention: "never"}}
	e := f.modelEngine(fm, Options{})
	f.advance(time.Hour)
	p1 := f.arrive("c1", "c1@x", f.shop("c1@x"), time.Minute)
	p2 := f.deliver("c2", "c2@x", f.shop("c2@x"))
	f.pass(e)
	at := arrived(t, e, "c1@x")
	if at.IsZero() {
		t.Fatal("no arrival")
	}
	f.touch(p2, f.now())
	drain(e)
	check := func(what string, by By) {
		t.Helper()
		v1, _ := e.Verdict("personal", "c1@x")
		v2, _ := e.Verdict("personal", "c2@x")
		if v1.By != by || v2.By != by {
			t.Fatalf("%s: by %s and %s, want %s", what, v1.By, v2.By, by)
		}
		if !v1.Arrived.Equal(at) {
			t.Errorf("%s: arrival %v, was %v", what, v1.Arrived, at)
		}
		if !v2.Arrived.IsZero() {
			t.Errorf("%s: added an arrival", what)
		}
	}
	check("the model's answer", ByModel)

	f.move(p1, "c1moved")
	f.move(p2, "c2moved")
	f.pass(e)
	check("a re-decision", ByModel)

	p, err := e.Preview(context.Background(), "personal", "c1@x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.CreateRule(p, Later); err != nil {
		t.Fatal(err)
	}
	f.pass(e)
	check("the user's rule", ByRule)

	if _, err := e.SetUser("personal", []string{"c1@x", "c2@x"}, Today); err != nil {
		t.Fatal(err)
	}
	check("the user's verdict", ByUser)
}

// The verdict file keeps the arrival, written only when set; a file
// without one still loads; a kept verdict never carries one.
func TestArrivalStore(t *testing.T) {
	at := time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC)
	f := File{Verdicts: map[string]Verdict{
		"a@x": {Attention: Today, By: ByRule, At: at, Arrived: at.Add(-time.Minute), Files: key},
		"u@x": {Attention: Never, By: ByUser, Final: true, At: at, Arrived: at.Add(-time.Minute)},
		"n@x": {Attention: Never, By: ByUser, Final: true, At: at},
	}, Rules: []Rule{}}
	b, err := encode(f)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), `"arrived":"2026-12-11T17:59:00Z"`); n != 2 || strings.Count(string(b), `"arrived"`) != 2 {
		t.Fatalf("file: %s", b)
	}
	g, err := parse(b)
	if err != nil {
		t.Fatal(err)
	}
	for id, v := range f.Verdicts {
		if !g.Verdicts[id].equal(v) {
			t.Errorf("%s: %+v", id, g.Verdicts[id])
		}
	}
	kept := Verdict{Attention: Today, By: ByRule, Final: true, At: at, Arrived: at, Files: key, Kept: true}
	if err := kept.validate(); err == nil {
		t.Error("a kept verdict that arrived")
	}
	if _, err := parse([]byte(`{"version":1,"revision":0,"verdicts":{"a@x":{"kind":"","attention":"today","by":"user","final":true,"verified":false,"at":"2026-12-11T18:00:00Z","arrived":"2026-12-11T18:00:00+01:00"}},"rules":[]}`)); err == nil {
		t.Error("a bad arrival parsed")
	}
}
