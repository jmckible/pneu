package imgstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jmckible/pneu/internal/imgproxy"
)

// ledgerText is the account's ledger file.
func ledgerText(t *testing.T, s *Store) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(s.state, acct))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func recordedInFile(t *testing.T, s *Store, gen string) bool {
	t.Helper()
	for _, l := range strings.Split(ledgerText(t, s), "\n") {
		if l == gen {
			return true
		}
	}
	return false
}

func after() (time.Time, bool) { return time.Unix(2_000_000_000, 0), true }

func prefetch(t *testing.T, s *Store, a Ask) error {
	t.Helper()
	return s.Prefetch(context.Background(), a.Account, a.Gen, a.Content, a.URLs)
}

// Prefetch commits the index, then writes the line: the generation is
// scanned, its images mapped, and nothing is fetched twice.
func TestPrefetchIndexThenLine(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	s.SetStart(acct, time.Unix(1_000_000_000, 0))
	u1, u2 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png"
	a := ask(page(u1, u2), u1, u2, u1)
	if st := s.State(acct, a.Gen, false, after); st != Pending {
		t.Fatalf("before: %s", st)
	}
	if err := prefetch(t, s, a); err != nil {
		t.Fatal(err)
	}
	ix := readIndexFile(t, s, a.Gen)
	if len(ix.urls) != 2 || ix.dirty || !recordedInFile(t, s, a.Gen) {
		t.Errorf("index %+v, ledger %q", ix, ledgerText(t, s))
	}
	if st := s.State(acct, a.Gen, false, after); st != Scanned {
		t.Errorf("after: %s", st)
	}
	if err := prefetch(t, s, a); err != nil || f.count(u1) != 1 || f.count(u2) != 1 {
		t.Errorf("again: %v, fetched %v", err, f.fetched)
	}
	if n := strings.Count(ledgerText(t, s), a.Gen); n != 1 {
		t.Errorf("the line %d times", n)
	}
}

// No URL, or none admitted, is an empty index, committed before the line:
// scanned, never evicted, so the page doesn't load at open.
func TestPrefetchEmptyIndex(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	s.SetStart(acct, time.Unix(1_000_000_000, 0))
	a := ask("<p>no images</p>")
	if err := prefetch(t, s, a); err != nil {
		t.Fatal(err)
	}
	if ix := readIndexFile(t, s, a.Gen); len(ix.urls) != 0 || !recordedInFile(t, s, a.Gen) {
		t.Errorf("%+v %q", ix, ledgerText(t, s))
	}
	if st := s.State(acct, a.Gen, false, after); st != Scanned {
		t.Errorf("%s", st)
	}
	// A URL the content doesn't hold is answered, unrecorded: still a line.
	b := ask("<p>x</p>", "https://cdn.example.com/absent.png")
	b.Gen = Gen("other@example.com", "body", []byte(b.Content))
	if err := prefetch(t, s, b); err != nil || f.total() != 0 || !recordedInFile(t, s, b.Gen) {
		t.Errorf("%v %d", err, f.total())
	}
}

// What a budget, busy or a full queue left unfetched waits for a click,
// and the line is written.
func TestPrefetchBudgetStillLines(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	u1, u2 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png"
	f.set(u1, imgproxy.Result{Cat: imgproxy.CatBudget})
	f.set(u2, imgproxy.Result{Cat: imgproxy.CatBusy})
	a := ask(page(u1, u2), u1, u2)
	if err := prefetch(t, s, a); err != nil {
		t.Fatal(err)
	}
	if ix := readIndexFile(t, s, a.Gen); len(ix.urls) != 0 || !recordedInFile(t, s, a.Gen) {
		t.Errorf("%+v %q", ix, ledgerText(t, s))
	}
	// A full queue: past MaxQueued, answered retry, unrecorded; the line.
	s.mu.Lock()
	s.queued = MaxQueued
	s.mu.Unlock()
	u3 := "https://cdn.example.com/3.png"
	b := ask(page(u3), u3)
	b.Gen = Gen("other@example.com", "body", []byte(b.Content))
	err := prefetch(t, s, b)
	s.mu.Lock()
	s.queued = 0
	s.mu.Unlock()
	if err != nil || f.count(u3) != 0 || !recordedInFile(t, s, b.Gen) {
		t.Errorf("a full queue: %v %d %q", err, f.count(u3), ledgerText(t, s))
	}
}

// Prefetch joins a POST's fetch in flight and waits for it, not three
// seconds: one fetch, and the line once it has returned.
func TestPrefetchCoalesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		s := open(t, newDirs(t), f, func(o *Options) { o.Wait = 10 * time.Millisecond })
		u := "https://cdn.example.com/1.png"
		gate := f.hold(u)
		a := ask(page(u), u)
		if ans := load(t, s, a); !ans.More {
			t.Fatalf("%+v", ans)
		}
		done := make(chan error, 1)
		go func() { done <- prefetch(t, s, a) }()
		time.Sleep(time.Hour) // the bubble's: everything else waits
		select {
		case err := <-done:
			t.Fatalf("returned with a fetch in flight: %v", err)
		default:
		}
		if recordedInFile(t, s, a.Gen) {
			t.Error("a line with a fetch in flight")
		}
		close(gate)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if f.count(u) != 1 || !recordedInFile(t, s, a.Gen) || len(readIndexFile(t, s, a.Gen).urls) != 1 {
			t.Errorf("fetched %d, ledger %q", f.count(u), ledgerText(t, s))
		}
	})
}

// An eviction between the last fetch's return and Prefetch's finish
// leaves the generation empty in memory, and the commit writes that: the
// line is still preceded by a committed index (scanned, not evicted).
func TestPrefetchEvictedBeforeFinish(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	s.SetStart(acct, time.Unix(1_000_000_000, 0))
	u := "https://cdn.example.com/1.png"
	a := ask(page(u), u)
	s.prefetched = func() {
		s.prefetched = nil
		s.mu.Lock()
		s.limit = 1
		s.mu.Unlock()
		s.evict()
		s.mu.Lock()
		s.limit = DefaultCacheBytes
		s.mu.Unlock()
		if _, err := os.Stat(s.genDir(acct, a.Gen)); !os.IsNotExist(err) {
			t.Errorf("not evicted: %v", err)
		}
	}
	if err := prefetch(t, s, a); err != nil {
		t.Fatal(err)
	}
	if ix := readIndexFile(t, s, a.Gen); len(ix.urls) != 0 || ix.dirty {
		t.Errorf("index %+v", ix)
	}
	if !recordedInFile(t, s, a.Gen) {
		t.Error("no line")
	}
	if st := s.State(acct, a.Gen, false, after); st != Scanned {
		t.Errorf("%s", st)
	}
}

// A call whose index commit fails inside run is a storage failure: no
// line, though the finish could commit.
func TestPrefetchRunCommitFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		s := open(t, newDirs(t), f)
		u := "https://cdn.example.com/1.png"
		gate := f.hold(u)
		a := ask(page(u), u)
		dir := s.genDir(acct, a.Gen)
		go func() {
			synctest.Wait() // the reservation is on disk, the fetch held
			os.Remove(filepath.Join(dir, indexName))
			os.Mkdir(filepath.Join(dir, indexName), 0o700)
			close(gate)
		}()
		s.prefetched = func() { os.Remove(filepath.Join(dir, indexName)) }
		if err := prefetch(t, s, a); !errors.Is(err, ErrStorage) {
			t.Errorf("%v", err)
		}
		if recordedInFile(t, s, a.Gen) {
			t.Error("a line after a storage failure")
		}
		// An image that couldn't be written is a storage failure too.
		s.prefetched = nil
		u2 := "https://cdn.example.com/2.png"
		b := ask(page(u2), u2)
		b.Gen = Gen("other@example.com", "body", []byte(b.Content))
		os.MkdirAll(filepath.Join(s.genDir(acct, b.Gen), "0"), 0o700)
		if err := prefetch(t, s, b); !errors.Is(err, ErrStorage) || recordedInFile(t, s, b.Gen) {
			t.Errorf("an image's write failed: %v", err)
		}
	})
}

// The index is committed before the line: fail the commit, then the
// ledger write, and in neither case is there a line without an index.
func TestPrefetchIndexBeforeLine(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	s.SetStart(acct, time.Unix(1_000_000_000, 0))
	u := "https://cdn.example.com/1.png"
	a := ask(page(u), u)
	dir := s.genDir(acct, a.Gen)
	// The commit fails: no line.
	s.prefetched = func() {
		os.Remove(filepath.Join(dir, indexName))
		os.Mkdir(filepath.Join(dir, indexName), 0o700)
	}
	if err := prefetch(t, s, a); err == nil || recordedInFile(t, s, a.Gen) {
		t.Errorf("the commit failed: %v, %q", err, ledgerText(t, s))
	}
	os.Remove(filepath.Join(dir, indexName))
	s.prefetched = nil
	idle(t, s)
	fetched := f.count(u)
	// The ledger write fails: the index is there, the line isn't, and the
	// message is still pending.
	s.ledgerFaults = func(written bool) error {
		if !written {
			return errors.New("full")
		}
		return nil
	}
	if err := prefetch(t, s, a); err == nil || recordedInFile(t, s, a.Gen) {
		t.Errorf("the ledger write failed: %v", err)
	}
	if ix := readIndexFile(t, s, a.Gen); len(ix.urls) != 1 {
		t.Errorf("index %+v", ix)
	}
	if st := s.State(acct, a.Gen, false, after); st != Pending {
		t.Errorf("%s", st)
	}
	s.ledgerFaults = nil
	if err := prefetch(t, s, a); err != nil || !recordedInFile(t, s, a.Gen) || f.count(u) != fetched+1 {
		t.Errorf("again: %v, fetched %d", err, f.count(u))
	}
}

// Shutdown before Prefetch finishes writes no line.
func TestPrefetchStopped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		ctx, stop := context.WithCancel(context.Background())
		s := open(t, newDirs(t), f, func(o *Options) { o.Context = ctx })
		u := "https://cdn.example.com/1.png"
		f.hold(u)
		a := ask(page(u), u)
		go func() {
			synctest.Wait()
			if n := f.count(u); n != 1 {
				t.Errorf("stopped with %d fetches held, want 1", n)
			}
			stop()
		}()
		if err := prefetch(t, s, a); !errors.Is(err, ErrStopped) || recordedInFile(t, s, a.Gen) {
			t.Errorf("%v", err)
		}
		// The caller's context too.
		b := ask(page(u), u)
		b.Gen = Gen("other@example.com", "body", []byte(b.Content))
		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := s.Prefetch(cctx, acct, b.Gen, b.Content, nil); !errors.Is(err, ErrStopped) || recordedInFile(t, s, b.Gen) {
			t.Errorf("%v", err)
		}
	})
}

// A ledger append whose sync fails after its write is reread, not
// appended twice: start, generation and seen lines alike (D7).
func TestLedgerFailedSyncReread(t *testing.T) {
	d := newDirs(t)
	s := open(t, d, newFake())
	failSync := func(written bool) error {
		if written {
			return errors.New("sync")
		}
		return nil
	}
	s.ledgerFaults = failSync
	if err := s.SetStart(acct, time.Unix(1_000_000_000, 0)); err == nil {
		t.Error("a failed sync succeeded")
	}
	if start, bad := s.Start(acct); start != 1_000_000_000 || bad {
		t.Errorf("start %d %v", start, bad)
	}
	if err := s.SetStart(acct, time.Unix(1_000_000_001, 0)); err == nil {
		t.Error("a second start")
	}
	g := Gen("m@example.com", "body", nil)
	if err := s.Record(acct, g); err == nil {
		t.Error("a failed sync succeeded")
	}
	if _, _, recorded := s.ledgerView(acct, g); !recorded {
		t.Error("the line written isn't known")
	}
	fresh, err := s.MarkSeen(acct, []string{"a@x", "b@x"})
	if err == nil || fresh != nil {
		t.Errorf("a failed claim: %v %v", fresh, err)
	}
	if !s.Seen(acct, "a@x") || !s.Seen(acct, "b@x") {
		t.Error("the claims written aren't known")
	}
	s.ledgerFaults = nil
	if err := s.Record(acct, g); err != nil {
		t.Fatal(err)
	}
	if fresh, err := s.MarkSeen(acct, []string{"a@x", "b@x"}); err != nil || len(fresh) != 0 {
		t.Errorf("claimed again: %v %v", fresh, err)
	}
	text := ledgerText(t, s)
	if strings.Count(text, "start ") != 1 || strings.Count(text, g) != 1 || strings.Count(text, seenPrefix) != 2 {
		t.Errorf("ledger %q", text)
	}
	// A write that fails before it is written leaves nothing claimed.
	s.ledgerFaults = func(written bool) error {
		if !written {
			return errors.New("full")
		}
		return nil
	}
	if _, err := s.MarkSeen(acct, []string{"c@x"}); err == nil || s.Seen(acct, "c@x") {
		t.Errorf("an unwritten claim: %v", err)
	}
	// A ledger that then can't be read is bad: the account's mail pending.
	s.ledgerFaults = func(written bool) error {
		if written {
			os.Remove(filepath.Join(d.state, acct))
			os.Mkdir(filepath.Join(d.state, acct), 0o700)
			return errors.New("sync")
		}
		return nil
	}
	s.MarkSeen(acct, []string{"d@x"})
	if _, bad := s.Start(acct); !bad {
		t.Error("an unreadable ledger after a failed write isn't bad")
	}
	if st := s.State(acct, g, false, after); st != Pending {
		t.Errorf("%s", st)
	}
}

// MarkSeen answers only the claims it wrote: one already there is
// someone else's.
func TestMarkSeen(t *testing.T) {
	d := newDirs(t)
	s := open(t, d, newFake())
	if fresh, err := s.MarkSeen(acct, []string{"a@x", "b@x", "a@x"}); err != nil || fmt.Sprint(fresh) != "[a@x b@x]" {
		t.Fatalf("%v %v", fresh, err)
	}
	if fresh, err := s.MarkSeen(acct, []string{"b@x", "c@x"}); err != nil || fmt.Sprint(fresh) != "[c@x]" {
		t.Errorf("%v %v", fresh, err)
	}
	if s.Seen(acct, "d@x") || !s.Seen(acct, "c@x") {
		t.Error("seen")
	}
	if _, err := s.MarkSeen("..", []string{"a@x"}); err == nil {
		t.Error("claimed under ..")
	}
	// Another store over the same file reads the claims.
	s2 := open(t, d, newFake())
	if !s2.Seen(acct, "a@x") || !s2.Seen(acct, "c@x") || s2.Seen(acct, "d@x") {
		t.Error("claims not read back")
	}
}

// A seen line survives a torn tail: the torn part is ignored when read
// and cut before the next append, and the claim before it stands.
func TestSeenTornTail(t *testing.T) {
	d := newDirs(t)
	s := open(t, d, newFake())
	s.SetStart(acct, time.Unix(1_000_000_000, 0))
	s.MarkSeen(acct, []string{"a@x"})
	path := filepath.Join(d.state, acct)
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("seen 0123")
	f.Close()
	s2 := open(t, d, newFake())
	if !s2.Seen(acct, "a@x") {
		t.Fatal("the claim before a torn tail is lost")
	}
	if _, err := s2.MarkSeen(acct, []string{"b@x"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], seenPrefix) || !strings.HasPrefix(lines[2], seenPrefix) || bytes.Contains(b, []byte("seen 0123\n")) {
		t.Errorf("ledger %q", b)
	}
	if l := readLedger(path); !l.seen[seenKey("a@x")] || !l.seen[seenKey("b@x")] || l.bad || l.start != 1_000_000_000 {
		t.Errorf("%+v", l)
	}
}

// A ledger 4b wrote reads as it did; a seen line is neither of the two
// shapes 4b's reader takes (a generation, a start), so it ignores it.
func TestLedgerFormats(t *testing.T) {
	d := newDirs(t)
	g := Gen("m@example.com", "body", nil)
	os.MkdirAll(d.state, 0o700)
	path := filepath.Join(d.state, acct)
	os.WriteFile(path, []byte("start 1000000000\n"+g+"\n"), 0o600)
	s := open(t, d, newFake())
	if start, bad := s.Start(acct); start != 1_000_000_000 || bad {
		t.Errorf("start %d %v", start, bad)
	}
	if _, _, recorded := s.ledgerView(acct, g); !recorded {
		t.Error("an old line unread")
	}
	s.MarkSeen(acct, []string{"a@x"})
	b, _ := os.ReadFile(path)
	for line := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		if strings.HasPrefix(line, seenPrefix) && (ValidGen(line) || strings.HasPrefix(line, "start")) {
			t.Errorf("4b's reader would take %q", line)
		}
	}
	// Seen lines of the wrong shape are ignored, not bad.
	os.WriteFile(path, []byte("start 1000000000\nseen xyz\nseen "+strings.Repeat("A", 64)+"\n"), 0o600)
	if l := readLedger(path); l.bad || len(l.seen) != 0 || l.start != 1_000_000_000 {
		t.Errorf("%+v", l)
	}
}

// State takes the generation's lock for its look at the directory (D5):
// asked during a replacement (the directory renamed aside, the empty one
// not yet made), it waits, and never says evicted.
func TestStateDuringReplacement(t *testing.T) {
	f := newFake()
	s := open(t, newDirs(t), f)
	s.SetStart(acct, time.Unix(1_000_000_000, 0))
	u := "https://cdn.example.com/1.png"
	a := ask(page(u), u)
	if err := prefetch(t, s, a); err != nil {
		t.Fatal(err)
	}
	idle(t, s)
	os.WriteFile(filepath.Join(s.genDir(acct, a.Gen), indexName), []byte("{"), 0o600)
	got := make(chan State, 1)
	var once sync.Once
	early := false
	s.replacing = func() {
		once.Do(func() {
			if _, err := os.Stat(s.genDir(acct, a.Gen)); !os.IsNotExist(err) {
				t.Errorf("mid-replacement, the directory is there: %v", err)
			}
			go func() { got <- s.State(acct, a.Gen, false, after) }()
			poll(t, "State waiting for the lock", func() bool {
				select {
				case st := <-got:
					early = true
					t.Errorf("answered from inside a replacement: %s", st)
				default:
				}
				return early || waitsForLock("State")
			})
		})
	}
	load(t, s, Ask{Account: acct, Gen: a.Gen, Content: a.Content})
	if early {
		return
	}
	if st := <-got; st != Scanned {
		t.Errorf("%s", st)
	}
}

// The cursor: written and read back, 0600 in a 0700 .at; none, or one
// that isn't one, reads as none.
func TestCursor(t *testing.T) {
	d := newDirs(t)
	s := open(t, d, newFake())
	if c := s.Cursor(acct); c != "" {
		t.Errorf("no cursor: %q", c)
	}
	if err := s.SetCursor(acct, "9740c528-7b4d 12"); err != nil {
		t.Fatal(err)
	}
	if c := s.Cursor(acct); c != "9740c528-7b4d 12" {
		t.Errorf("%q", c)
	}
	fi, _ := os.Stat(filepath.Join(d.state, cursorDir, acct))
	di, _ := os.Stat(filepath.Join(d.state, cursorDir))
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Errorf("modes %v %v", fi.Mode(), di.Mode())
	}
	for _, bad := range []string{"", "a\nb", strings.Repeat("x", maxCursor+1)} {
		if err := s.SetCursor(acct, bad); err == nil {
			t.Errorf("%q written", bad)
		}
	}
	if err := s.SetCursor("..", "x 1"); err == nil {
		t.Error("a cursor under ..")
	}
	path := filepath.Join(d.state, cursorDir, acct)
	if b, _ := os.ReadFile(path); string(b) != "9740c528-7b4d 12\n" {
		t.Errorf("written %q", b)
	}
	// A cursor ends in its newline: one torn short of it is none, so a
	// pass sweeps rather than list from a shortened revision.
	for text, want := range map[string]string{
		"x 1\n":                                 "x 1",
		"db1 12":                                "",
		"db1 1":                                 "",
		"x 1\n\n":                               "",
		"\n":                                    "",
		"x\n1\n":                                "",
		strings.Repeat("x", maxCursor) + "\n":   strings.Repeat("x", maxCursor),
		strings.Repeat("x", maxCursor+1) + "\n": "",
	} {
		os.WriteFile(path, []byte(text), 0o600)
		if c := s.Cursor(acct); c != want {
			t.Errorf("%q read as %q", text, c)
		}
	}
	os.Remove(path)
	target := filepath.Join(d.state, "elsewhere")
	os.WriteFile(target, []byte("x 1"), 0o600)
	os.Symlink(target, path)
	if c := s.Cursor(acct); c != "" {
		t.Errorf("a cursor through a symlink: %q", c)
	}
}

// A ledger that can't be read claims nothing: MarkSeen answers an error
// and writes no line.
func TestMarkSeenBadLedger(t *testing.T) {
	d := newDirs(t)
	os.MkdirAll(d.state, 0o700)
	path := filepath.Join(d.state, acct)
	os.WriteFile(path, []byte("start x\n"), 0o600)
	s := open(t, d, newFake())
	if _, bad := s.Start(acct); !bad {
		t.Fatal("not bad")
	}
	if fresh, err := s.MarkSeen(acct, []string{"a@x"}); err == nil || fresh != nil {
		t.Errorf("claimed from a bad ledger: %v %v", fresh, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "start x\n" {
		t.Errorf("ledger %q", b)
	}
}

// Prefetch waits for the calls it joined though its start failed: the
// reservation's commit fails with another call's fetch in flight, and
// the error is answered only once that call has returned (D15).
func TestPrefetchStartFailsWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		s := open(t, newDirs(t), f, func(o *Options) { o.Wait = 10 * time.Millisecond })
		u1, u2 := "https://cdn.example.com/1.png", "https://cdn.example.com/2.png"
		gate := f.hold(u1)
		a := ask(page(u1, u2), u1)
		if ans := load(t, s, a); !ans.More {
			t.Fatalf("%+v", ans)
		}
		ix := filepath.Join(s.genDir(acct, a.Gen), indexName)
		os.Remove(ix)
		os.Mkdir(ix, 0o700)
		done := make(chan error, 1)
		go func() { done <- s.Prefetch(context.Background(), acct, a.Gen, a.Content, []string{u1, u2}) }()
		time.Sleep(time.Hour) // the bubble's: everything else waits
		select {
		case err := <-done:
			t.Fatalf("returned with a joined call in flight: %v", err)
		default:
		}
		close(gate)
		if err := <-done; err == nil || recordedInFile(t, s, a.Gen) {
			t.Errorf("%v, ledger %q", err, ledgerText(t, s))
		}
		if f.count(u2) != 0 {
			t.Error("a fetch started without its reservation")
		}
		os.Remove(ix)
	})
}

// syncs records each directory synced, in order, from here on; fail, if
// set, answers for one. Installed before the store opens, so it outlives
// the store's Close.
func syncs(t *testing.T, fail func(dir string) error) *[]string {
	var mu sync.Mutex
	var got []string
	old := syncDir
	syncDir = func(dir string) error {
		mu.Lock()
		got = append(got, dir)
		mu.Unlock()
		if fail != nil {
			if err := fail(dir); err != nil {
				return err
			}
		}
		return old(dir)
	}
	t.Cleanup(func() { syncDir = old })
	return &got
}

func count(list []string, x string) int {
	n := 0
	for _, e := range list {
		if e == x {
			n++
		}
	}
	return n
}

// An entry a write depends on is synced in the directory that holds it:
// the roots New makes, the ledger file when it is made, an account's
// cache directory before a line names its generation, and .at. A sync
// that fails is owed, and tried again by the next write.
func TestDirEntriesSynced(t *testing.T) {
	failState := false
	d := newDirs(t)
	got := syncs(t, func(dir string) error {
		if failState && dir == d.state {
			return errors.New("sync")
		}
		return nil
	})
	f := newFake()
	s := open(t, d, f)
	for _, root := range []string{d.state, d.cache} {
		for p := root; p != filepath.Dir(filepath.Dir(filepath.Dir(root))); p = filepath.Dir(p) {
			if count(*got, filepath.Dir(p)) == 0 {
				t.Errorf("%s made and %s not synced: %q", p, filepath.Dir(p), *got)
			}
		}
	}
	*got = nil
	open(t, d, f) // the roots are there: nothing made, nothing synced
	if len(*got) != 0 {
		t.Errorf("an existing root's parent synced: %q", *got)
	}
	// The ledger file made: the state directory synced, once.
	if _, err := s.MarkSeen(acct, []string{"a@x"}); err != nil {
		t.Fatal(err)
	}
	s.MarkSeen(acct, []string{"b@x"})
	if count(*got, d.state) != 1 {
		t.Errorf("state directory synced %d times: %q", count(*got, d.state), *got)
	}
	// Its sync failing: the next write tries it again.
	failState = true
	if _, err := s.MarkSeen("home", []string{"a@x"}); err == nil {
		t.Error("a ledger whose entry isn't synced claimed")
	}
	failState = false
	*got = nil
	if _, err := s.MarkSeen("home", []string{"b@x"}); err != nil || count(*got, d.state) != 1 {
		t.Errorf("the owed sync not tried again: %v %q", err, *got)
	}
	// A generation's account directory: the cache root synced before the
	// line.
	*got = nil
	s.ledgerFaults = func(written bool) error {
		if !written {
			*got = append(*got, "append")
		}
		return nil
	}
	u := "https://cdn.example.com/1.png"
	a := ask(page(u), u)
	if err := prefetch(t, s, a); err != nil {
		t.Fatal(err)
	}
	if i, j := slices.Index(*got, d.cache), slices.Index(*got, "append"); i < 0 || j < i {
		t.Errorf("cache root not synced before the line: %q", *got)
	}
	s.ledgerFaults = nil
	// .at made: the state directory synced.
	*got = nil
	if err := s.SetCursor(acct, "db1 1"); err != nil || count(*got, d.state) != 1 {
		t.Errorf(".at's entry not synced: %v %q", err, *got)
	}
	*got = nil
	s.SetCursor(acct, "db1 2")
	if len(*got) != 0 {
		t.Errorf("a cursor's rename synced: %q", *got)
	}
}
