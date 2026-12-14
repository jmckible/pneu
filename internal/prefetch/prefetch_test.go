package prefetch

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/imgstore"
)

const acct = "work"

var (
	start   = time.Unix(1_800_000_000, 0)
	before  = start.Add(-time.Second)
	arrived = start.Add(time.Hour)
)

// msg is a message as the fake mail holds it.
type msg struct {
	newest   time.Time
	timeOK   bool
	held     bool
	html     string // "" for no HTML body
	frameOK  *bool  // the whole read's time, if it differs from the headers'
	state    imgstore.State
	frameErr int // MailFrame fails this many times
	panics   bool
}

// fakeMail is the mail a pass reads, and a log of what it was asked.
type fakeMail struct {
	mu       sync.Mutex
	rev      string
	msgs     map[string]*msg
	order    []string
	notReady map[string]bool
	since    []int64
	sinceErr error
	headErr  error
	heads    [][]string
	frames   []string
	log      *[]string
	onSince  func()
	onFrame  func(id string) // as a read returns
}

func (m *fakeMail) record(e string) {
	if m.log != nil {
		*m.log = append(*m.log, e)
	}
}

func (m *fakeMail) AccountReady(account string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.notReady[account]
}

func (m *fakeMail) MailRevision(ctx context.Context, account string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rev, nil
}

func (m *fakeMail) MailSince(ctx context.Context, account string, from int64) ([]string, error) {
	m.mu.Lock()
	m.since = append(m.since, from)
	f := m.onSince
	ids, err := slices.Clone(m.order), m.sinceErr
	m.mu.Unlock()
	if f != nil {
		f()
	}
	return ids, err
}

func (m *fakeMail) MailHeads(ctx context.Context, account string, ids []string) ([]Head, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.heads = append(m.heads, ids)
	if m.headErr != nil {
		return nil, m.headErr
	}
	var out []Head
	for _, id := range ids {
		if x, ok := m.msgs[id]; ok {
			out = append(out, Head{ID: id, Newest: x.newest, TimeOK: x.timeOK, Held: x.held})
		}
	}
	return out, nil
}

func (m *fakeMail) MailFrame(ctx context.Context, account, id string) (Frame, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.frames = append(m.frames, id)
	m.record("frame " + id)
	x, ok := m.msgs[id]
	if !ok {
		return Frame{}, ErrGone
	}
	if x.panics {
		panic("a step")
	}
	if x.frameErr > 0 {
		x.frameErr--
		return Frame{}, errors.New("notmuch")
	}
	f := Frame{TimeOK: x.timeOK}
	if x.frameOK != nil {
		f.TimeOK = *x.frameOK
	}
	if x.html != "" {
		f.HTML, f.Content, f.Gen, f.State = true, x.html, imgstore.Gen(id, "body", []byte(x.html)), x.state
	}
	if m.onFrame != nil {
		m.onFrame(id)
	}
	return f, nil
}

func (m *fakeMail) framed(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.frames, id)
}

// fakeStore is the ledger, the cursor and Prefetch, in memory. start and
// bad are acct's; others and badOthers the rest's.
type fakeStore struct {
	mu           sync.Mutex
	start        int64
	bad          bool
	others       map[string]int64
	badOthers    map[string]bool
	startErr     func(account string, t time.Time) error // under mu: may leave what a reread finds
	seen         map[string]bool
	cursor       string
	setCursor    int
	markErr      func(ids []string) error
	claimedBy    map[string]bool // claimed by someone else between listing and claim
	prefetchErr  map[string]int  // fails this many times
	prefetched   map[string][]string
	prefetchHook func(ctx context.Context, id string)
	gens         map[string]string // gen → id
	log          *[]string
	starts       []string
}

func newFakes() (*fakeMail, *fakeStore, *[]string) {
	log := &[]string{}
	m := &fakeMail{rev: "db1 10", msgs: map[string]*msg{}, notReady: map[string]bool{}, log: log}
	s := &fakeStore{start: start.Unix(), others: map[string]int64{}, badOthers: map[string]bool{},
		seen: map[string]bool{}, claimedBy: map[string]bool{},
		prefetchErr: map[string]int{}, prefetched: map[string][]string{}, gens: map[string]string{}, log: log}
	return m, s, log
}

func (m *fakeMail) add(id string, x *msg) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if x.state == "" {
		x.state = imgstore.Pending
	}
	m.msgs[id] = x
	m.order = append(m.order, id)
}

func (s *fakeStore) Start(account string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if account != acct {
		return s.others[account], s.badOthers[account]
	}
	return s.start, s.bad
}

func (s *fakeStore) SetStart(account string, t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starts = append(s.starts, account)
	*s.log = append(*s.log, "start "+account)
	if s.startErr != nil {
		if err := s.startErr(account, t); err != nil {
			return err
		}
	}
	if account == acct {
		s.start = t.Unix()
	} else {
		s.others[account] = t.Unix()
	}
	return nil
}

func (s *fakeStore) startsFor(account string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Count(strings.Join(s.starts, "\n")+"\n", account+"\n")
}

func (s *fakeStore) Seen(account, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[id]
}

func (s *fakeStore) MarkSeen(account string, ids []string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.markErr != nil {
		if err := s.markErr(ids); err != nil {
			return nil, err
		}
	}
	var fresh []string
	for _, id := range ids {
		if s.claimedBy[id] {
			s.seen[id] = true
		}
		if !s.seen[id] {
			s.seen[id] = true
			fresh = append(fresh, id)
		}
	}
	*s.log = append(*s.log, "claim "+strings.Join(ids, ","))
	return fresh, nil
}

func (s *fakeStore) Cursor(account string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursor
}

func (s *fakeStore) SetCursor(account, c string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursor = c
	s.setCursor++
	return nil
}

func (s *fakeStore) Prefetch(ctx context.Context, account, gen, content string, urls []string) error {
	s.mu.Lock()
	id := s.gens[gen]
	hook := s.prefetchHook
	s.mu.Unlock()
	if hook != nil {
		hook(ctx, id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	*s.log = append(*s.log, "prefetch "+id)
	if s.prefetchErr[id] > 0 {
		s.prefetchErr[id]--
		return errors.New("storage")
	}
	s.prefetched[id] = urls
	return nil
}

func (s *fakeStore) count(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range *s.log {
		if e == "prefetch "+id {
			n++
		}
	}
	return n
}

// pass runs one pass of acct, the fakes' gens map filled from the mail.
func runPass(t *testing.T, ctx context.Context, m *fakeMail, s *fakeStore) Report {
	t.Helper()
	m.mu.Lock()
	s.mu.Lock()
	for id, x := range m.msgs {
		if x.html != "" {
			s.gens[imgstore.Gen(id, "body", []byte(x.html))] = id
		}
	}
	s.mu.Unlock()
	m.mu.Unlock()
	return New(m, s, []string{acct}).pass(ctx, acct)
}

const img = `<img src="https://cdn.example.com/a.png">`

func boolp(b bool) *bool { return &b }

// The pass's checks, in order: seen (no notmuch call), the files' time
// (before the start: skipped, unclaimed), the claim (held and unreadable
// times claimed for the whole list first, and no more), then one whole
// read deciding body and state.
func TestPassOrder(t *testing.T) {
	m, s, log := newFakes()
	s.seen["seen"] = true
	m.add("seen", &msg{newest: arrived, timeOK: true, html: img})
	m.add("old", &msg{newest: before, timeOK: true, html: img})
	m.add("p1", &msg{newest: arrived, timeOK: true, html: img})
	m.add("untimed", &msg{timeOK: false, html: img})
	m.add("spam", &msg{newest: arrived, timeOK: true, held: true, html: img})
	m.add("text", &msg{newest: arrived, timeOK: true})
	m.add("scanned", &msg{newest: arrived, timeOK: true, html: img, state: imgstore.Scanned})
	m.add("nowHeld", &msg{newest: arrived, timeOK: true, html: img, state: imgstore.Held})
	m.add("nowUntimed", &msg{newest: arrived, timeOK: true, html: img, frameOK: boolp(false)})
	m.add("atStart", &msg{newest: start.Add(999 * time.Millisecond), timeOK: true, html: img})
	m.add("p2", &msg{newest: arrived, timeOK: true, html: img + `<img src="https://cdn.example.com/b.png">`})
	m.order = append(m.order, "gone")
	r := runPass(t, context.Background(), m, s)
	if !r.Whole || r.Prefetched != 3 || r.Failed != 0 || r.Listed != 12 {
		t.Errorf("%+v", r)
	}
	for _, h := range m.heads {
		if slices.Contains(h, "seen") {
			t.Error("a seen message's headers read")
		}
	}
	for _, id := range []string{"seen", "old", "untimed", "spam", "gone"} {
		if m.framed(id) {
			t.Errorf("%s read whole", id)
		}
	}
	if s.seen["old"] {
		t.Error("old mail claimed")
	}
	for _, id := range []string{"p1", "untimed", "spam", "text", "scanned", "nowHeld", "nowUntimed", "atStart", "p2"} {
		if !s.seen[id] {
			t.Errorf("%s unclaimed", id)
		}
	}
	for id, n := range map[string]int{"p1": 1, "atStart": 1, "p2": 1, "text": 0, "scanned": 0, "nowHeld": 0, "nowUntimed": 0, "spam": 0, "untimed": 0, "old": 0, "seen": 0} {
		if c := s.count(id); c != n {
			t.Errorf("%s prefetched %d times", id, c)
		}
	}
	if got := s.prefetched["p2"]; !slices.Equal(got, []string{"https://cdn.example.com/a.png", "https://cdn.example.com/b.png"}) {
		t.Errorf("p2's URLs %q", got)
	}
	// The held batch first, then each message: its claim, its read, its
	// prefetch.
	want := []string{"claim untimed,spam", "claim p1", "frame p1", "prefetch p1", "claim text", "frame text"}
	if !slices.Equal((*log)[:len(want)], want) {
		t.Errorf("order %q", *log)
	}
	if s.cursor != "db1 10" {
		t.Errorf("cursor %q", s.cursor)
	}
}

// A message held when it arrived and taken out of spam later is never
// fetched for by a pass: the first pass claimed it.
func TestHeldThenUnheld(t *testing.T) {
	m, s, _ := newFakes()
	m.add("x", &msg{newest: arrived, timeOK: true, held: true, html: img})
	runPass(t, context.Background(), m, s)
	m.msgs["x"].held = false
	m.rev = "db1 11"
	r := runPass(t, context.Background(), m, s)
	if s.count("x") != 0 || m.framed("x") || r.Claimed != 0 {
		t.Errorf("fetched for after it was un-held: %+v", r)
	}
	if m.since[1] != 10 {
		t.Errorf("the second pass listed from %d", m.since[1])
	}
}

// A message someone else claimed between the listing and the pass's claim
// (a write that took it out of spam, D2) isn't the pass's to fetch for.
func TestClaimedByAnother(t *testing.T) {
	m, s, _ := newFakes()
	m.add("x", &msg{newest: arrived, timeOK: true, html: img})
	s.claimedBy["x"] = true
	r := runPass(t, context.Background(), m, s)
	if s.count("x") != 0 || m.framed("x") || r.Claimed != 0 || !r.Whole {
		t.Errorf("%+v", r)
	}
}

// The claim precedes the fetch: a claim that fails ends the pass with
// nothing fetched for that message and the cursor where it was.
func TestClaimFails(t *testing.T) {
	m, s, _ := newFakes()
	m.add("a", &msg{newest: arrived, timeOK: true, html: img})
	m.add("b", &msg{newest: arrived, timeOK: true, html: img})
	s.markErr = func(ids []string) error {
		if slices.Contains(ids, "b") {
			return errors.New("full")
		}
		return nil
	}
	r := runPass(t, context.Background(), m, s)
	if s.count("a") != 1 || s.count("b") != 0 || m.framed("b") || r.Whole || s.setCursor != 0 {
		t.Errorf("%+v, cursor set %d", r, s.setCursor)
	}
	// The held batch's claim failing: nothing fetched for anything.
	m, s, _ = newFakes()
	m.add("held", &msg{newest: arrived, timeOK: true, held: true, html: img})
	m.add("a", &msg{newest: arrived, timeOK: true, html: img})
	s.markErr = func([]string) error { return errors.New("full") }
	if r := runPass(t, context.Background(), m, s); s.count("a") != 0 || r.Whole || s.setCursor != 0 {
		t.Errorf("%+v", r)
	}
}

// A step that fails is tried once more at the end of the same pass, then
// left claimed; a panic is a failed try.
func TestStepRetriedOnce(t *testing.T) {
	m, s, log := newFakes()
	m.add("once", &msg{newest: arrived, timeOK: true, html: img})
	m.add("twice", &msg{newest: arrived, timeOK: true, html: img})
	m.add("read", &msg{newest: arrived, timeOK: true, html: img, frameErr: 1})
	m.add("panics", &msg{newest: arrived, timeOK: true, html: img, panics: true})
	m.add("last", &msg{newest: arrived, timeOK: true, html: img})
	s.prefetchErr["once"], s.prefetchErr["twice"] = 1, 5
	r := runPass(t, context.Background(), m, s)
	if r.Prefetched != 3 || r.Failed != 2 || !r.Whole || s.cursor == "" {
		t.Errorf("%+v", r)
	}
	if s.count("twice") != 2 || s.count("once") != 2 || !s.seen["twice"] || !s.seen["panics"] {
		t.Errorf("tries %d %d", s.count("once"), s.count("twice"))
	}
	// The retries come after the whole list.
	last := -1
	for k, e := range *log {
		if e == "prefetch once" {
			last = k
		}
	}
	if i := slices.Index(*log, "prefetch last"); i < 0 || last < i {
		t.Errorf("order %q", *log)
	}
	// A later pass doesn't try them again: they are claimed.
	m.rev = "db1 11"
	before := len(*log)
	runPass(t, context.Background(), m, s)
	if len(*log) != before {
		t.Errorf("a later pass: %q", (*log)[before:])
	}
}

// The cursor: lists from the last whole pass's revision; a lost one, one
// of another database, one ahead of the database or one that doesn't
// parse sweeps.
func TestCursorSweeps(t *testing.T) {
	for _, tc := range []struct {
		cursor string
		from   int64
	}{
		{"", -1},
		{"db1 7", 7},
		{"db1 10", 10},
		{"db1 11", -1}, // ahead of the database (D9)
		{"db2 7", -1},  // another database
		{"db1 x", -1},
		{"db1 07", -1},
		{"db1", -1},
	} {
		m, s, _ := newFakes()
		s.cursor = tc.cursor
		runPass(t, context.Background(), m, s)
		if len(m.since) != 1 || m.since[0] != tc.from {
			t.Errorf("cursor %q: listed from %v", tc.cursor, m.since)
		}
		if s.cursor != "db1 10" {
			t.Errorf("cursor %q: moved to %q", tc.cursor, s.cursor)
		}
	}
	// A listing that fails leaves it.
	m, s, _ := newFakes()
	s.cursor = "db1 7"
	m.sinceErr = errors.New("notmuch")
	if r := runPass(t, context.Background(), m, s); r.Whole || s.cursor != "db1 7" {
		t.Errorf("%+v %q", r, s.cursor)
	}
	m.sinceErr = nil
	m.add("a", &msg{newest: arrived, timeOK: true, html: img})
	m.headErr = errors.New("notmuch")
	if r := runPass(t, context.Background(), m, s); r.Whole || s.cursor != "db1 7" || s.seen["a"] {
		t.Errorf("headers failed: %+v %q", r, s.cursor)
	}
}

// Shutdown mid-pass leaves the cursor and claims nothing it didn't reach.
func TestShutdownMidPass(t *testing.T) {
	m, s, _ := newFakes()
	m.add("a", &msg{newest: arrived, timeOK: true, html: img})
	m.add("b", &msg{newest: arrived, timeOK: true, html: img})
	ctx, stop := context.WithCancel(context.Background())
	s.prefetchHook = func(ctx context.Context, id string) {
		if id == "a" {
			stop()
		}
	}
	s.prefetchErr["a"] = 1 // the store answers a stopped Prefetch with an error
	r := runPass(t, ctx, m, s)
	if r.Whole || s.setCursor != 0 || s.seen["b"] || m.framed("b") || s.count("a") != 1 {
		t.Errorf("%+v, cursor set %d, b seen %v", r, s.setCursor, s.seen["b"])
	}
}

// No start, an unreadable one, or an account not ready: no pass.
func TestNoPass(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fakeMail, *fakeStore)
	}{
		{"no start", func(m *fakeMail, s *fakeStore) { s.start = 0 }},
		{"bad start", func(m *fakeMail, s *fakeStore) { s.start, s.bad = 0, true }},
		{"not ready", func(m *fakeMail, s *fakeStore) { m.notReady[acct] = true }},
	} {
		m, s, _ := newFakes()
		m.add("a", &msg{newest: arrived, timeOK: true, html: img})
		tc.setup(m, s)
		if r := runPass(t, context.Background(), m, s); r.Ran || len(m.since) != 0 || s.seen["a"] {
			t.Errorf("%s: %+v", tc.name, r)
		}
	}
	// A start that goes bad mid-pass stops it.
	m, s, _ := newFakes()
	m.add("a", &msg{newest: arrived, timeOK: true, html: img})
	m.add("b", &msg{newest: arrived, timeOK: true, html: img})
	s.prefetchHook = func(_ context.Context, id string) {
		s.mu.Lock()
		s.bad = true
		s.mu.Unlock()
	}
	if r := runPass(t, context.Background(), m, s); r.Whole || s.seen["b"] {
		t.Errorf("%+v", r)
	}
}

// A ledger that goes bad mid-pass admits nothing: a step that finds it so
// once its read returns fetches nothing and ends the pass (no retry), and
// a pass that saw it so at any point, its last retry included, leaves the
// cursor.
func TestBadLedgerAdmitsNothing(t *testing.T) {
	m, s, _ := newFakes()
	m.add("a", &msg{newest: arrived, timeOK: true, html: img})
	m.add("b", &msg{newest: arrived, timeOK: true, html: img})
	m.onFrame = func(id string) {
		if id == "a" {
			s.mu.Lock()
			s.bad = true // another write's reread couldn't read the file
			s.mu.Unlock()
		}
	}
	r := runPass(t, context.Background(), m, s)
	if s.count("a") != 0 || m.framed("b") || r.Whole || s.setCursor != 0 || r.Failed != 0 {
		t.Errorf("bad after the read: %+v, prefetched %d, cursor set %d", r, s.count("a"), s.setCursor)
	}
	if n := slices.Index(m.frames, "a"); n < 0 || slices.Contains(m.frames[n+1:], "a") {
		t.Errorf("read again: %q", m.frames)
	}
	// Gone bad during the last retry's Prefetch: the cursor stays.
	m, s, _ = newFakes()
	m.add("a", &msg{newest: arrived, timeOK: true, html: img})
	s.prefetchErr["a"] = 1
	tries := 0
	s.prefetchHook = func(_ context.Context, id string) {
		if tries++; tries == 2 {
			s.mu.Lock()
			s.bad = true
			s.mu.Unlock()
		}
	}
	if r := runPass(t, context.Background(), m, s); r.Whole || s.setCursor != 0 || s.count("a") != 2 {
		t.Errorf("bad in the last retry: %+v, cursor set %d", r, s.setCursor)
	}
}

// No pass runs while a ready account whose ledger can be read has no
// start: what was kicked stays queued, and the starts are tried again at
// the next kick, not in a loop. A failed write is taken at what the
// ledger then says: a line it left, or a ledger it left bad, lets the
// pass run.
func TestStartsHoldPasses(t *testing.T) {
	m, s, _ := newFakes()
	s.startErr = func(account string, tm time.Time) error {
		if account == "home" {
			return errors.New("full")
		}
		return nil
	}
	p := New(m, s, []string{acct, "home"})
	passes := make(chan string, 10)
	p.passed = func(account string, r Report) { passes <- account }
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	defer func() { stop(); <-done }()
	p.Kick(acct)
	select {
	case a := <-passes:
		t.Fatalf("a pass of %s while home has no start", a)
	case <-time.After(100 * time.Millisecond):
	}
	if n := s.startsFor("home"); n != 1 {
		t.Errorf("home's start tried %d times with no kick since", n)
	}
	// The next kick tries again; still failing, still no pass.
	p.Kick("home")
	select {
	case a := <-passes:
		t.Fatalf("a pass of %s while home has no start", a)
	case <-time.After(100 * time.Millisecond):
	}
	if n := s.startsFor("home"); n != 2 {
		t.Errorf("home's start tried %d times after a second kick", n)
	}
	// A failed write that left its line: the reread's start counts, and
	// the queue kept acct's pass ahead of home's.
	s.mu.Lock()
	s.startErr = func(account string, tm time.Time) error {
		if account == "home" {
			s.others["home"] = tm.Unix()
			return errors.New("sync")
		}
		return nil
	}
	s.mu.Unlock()
	p.Kick(acct)
	for _, want := range []string{acct, "home"} {
		select {
		case a := <-passes:
			if a != want {
				t.Errorf("pass of %s, want %s", a, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no pass of %s once home's start was there", want)
		}
	}
	// A failed write whose reread finds the ledger bad: no start is owed
	// there (its mail is pending), and the others' passes run.
	m2, s2, _ := newFakes()
	s2.startErr = func(account string, tm time.Time) error {
		if account == "home" {
			s2.badOthers["home"] = true
			return errors.New("sync")
		}
		return nil
	}
	p2 := New(m2, s2, []string{acct, "home"})
	if !p2.starts(context.Background()) {
		t.Error("a bad ledger's account held the passes")
	}
}

// Kick never blocks; a kick during a pass runs one more; the worker
// writes each ready account's start before any pass, and returns when its
// context ends.
func TestWorker(t *testing.T) {
	m, s, log := newFakes()
	s.start = 0
	m.notReady["home"] = true
	p := New(m, s, []string{acct, "home"})
	for range 1000 {
		p.Kick(acct)
		p.Kick("nobody")
	}
	passes := make(chan Report, 10)
	p.passed = func(account string, r Report) { passes <- r }
	listings := 0
	m.onSince = func() {
		listings++
		if listings == 1 {
			p.Kick(acct) // during the pass
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	// First pass: starts() writes acct's start (home isn't ready), then
	// the pass runs with it.
	r := <-passes
	if !r.Ran || !slices.Equal(s.starts, []string{acct}) || (*log)[0] != "start "+acct {
		t.Fatalf("%+v, starts %v", r, s.starts)
	}
	<-passes // the one more, kicked during the first
	select {
	case r := <-passes:
		t.Errorf("an extra pass: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	// An account that becomes ready gets its start before the next pass
	// of any account.
	m.mu.Lock()
	m.notReady["home"] = false
	m.mu.Unlock()
	p.Kick(acct)
	<-passes
	if !slices.Equal(s.starts, []string{acct, "home"}) {
		t.Errorf("home's start not written: %v", s.starts)
	}
	stop()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run outlived its context")
	}
	p.Kick(acct) // never blocks, with no worker
}
