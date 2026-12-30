package web

// Attention in the lists, the account view and the bar (docs/attention.md
// "Threads and lists", "The bar"). A thread's attention is the highest
// among its inbox messages, from the search's matched ids, so a thread is
// in exactly one of Inbox, Later and Noise. Only an account whose
// attention is on and healthy is sorted (attnActive); any other sends all
// its inbox to Inbox and counts its unread mail as today.

import (
	"cmp"
	"context"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/notmuch"
)

// attnViews are the lists cut from tag:inbox by attention, with the levels
// each shows.
var attnViews = map[string][]attention.Level{
	"inbox": {attention.Now, attention.Today},
	"later": {attention.Later},
	"noise": {attention.Never},
}

// attnActive: the account's inbox is sorted by its verdicts. Attention off,
// or its verdicts unreadable, unwritten or stale (any health but ok), and
// everything is Inbox, as it was before attention.
func (s *Server) attnActive(account string) bool {
	return s.Attention != nil && s.Attention.Snapshot(account).Sorted
}

// attnAny: some account has attention on, so the tube shows Later and
// Noise.
func (s *Server) attnAny() bool {
	if s.Attention == nil {
		return false
	}
	return slices.ContainsFunc(s.Accounts, func(a notmuch.Account) bool { return s.Attention.On(a.Name) })
}

// AttentionChanged is a pass that changed verdicts: every page reloads its
// list (a thread may have moved between Inbox, Later and Noise), and the
// bar's counts are rewritten.
func (s *Server) AttentionChanged(string) {
	s.ViewChanged()
	s.StatusChanged()
}

// AttentionHealth is the account's attention health changing: its line in
// the account view, and, since only a healthy account is sorted, every
// list and the bar.
func (s *Server) AttentionHealth(account string) {
	s.AccountChanged(account)
	s.ViewChanged()
	s.StatusChanged()
}

// ---- scans -----------------------------------------------------------------

// A sorted account's inbox is read whole into a snapshot, each thread with
// its level, and the lists slice it; its unread inbox the same way for the
// bar. Each scan is cached against the database's revision and the
// account's verdict generation, and concurrent requests share one scan.
const (
	// snapBound bounds an inbox snapshot: past it the oldest threads
	// aren't sorted, and the lists say so (inboxSnap.cut).
	snapBound = 20000
	// snapChunk is one read of a scan.
	snapChunk = 2000
	// snapTries bounds the scans of one flight while the database or the
	// verdicts move under it.
	snapTries = 3
	// snapTimeout bounds one flight, whoever waits for it.
	snapTimeout = time.Minute
)

type scanKind int

const (
	scanInbox  scanKind = iota // tag:inbox, an *inboxSnap
	scanUnread                 // unreadQuery, an *unreadTally
)

type scanKey struct {
	account string
	kind    scanKind
}

// scanned is a scan's result as of a revision and a generation.
type scanned struct {
	rev string
	gen uint64
	val any
}

// flight is one scan in progress; done closes when val, stable and err
// are set, and with stable, rev and gen, the moment val is of.
type flight struct {
	done   chan struct{}
	val    any
	stable bool
	err    error
	rev    string
	gen    uint64
}

type scans struct {
	mu     sync.Mutex
	done   map[scanKey]scanned
	flying map[scanKey]*flight
	runs   atomic.Int64 // scans run, for tests
	// bound, chunk and timeout are snapBound, snapChunk and snapTimeout.
	// Only a test sets others, on its own server.
	bound, chunk int
	timeout      time.Duration
	// afterRead runs after each scan's read, before its check; joined,
	// when a request joins a flight it didn't start. Tests only.
	afterRead func(scanKey)
	joined    func(scanKey)
}

// scan is the account's kind of scan: the cached one if the revision and
// generation still match, else one flight's, shared with every request
// asking meanwhile. A waiter leaving (ctx) doesn't cancel the flight.
// stable: the database and the verdicts were the same after the scan as
// before it, so the result is one moment's (and cached); a flight that
// kept seeing them move returns its last result unstable. A flight joined
// may have held still at a moment before this request's own revision or
// generation (a verdict written as it ended): that result isn't this
// request's, and it asks again, at most snapTries times, then has it
// unstable.
func (s *Server) scan(ctx context.Context, a notmuch.Account, kind scanKind) (any, bool, error) {
	key := scanKey{a.Name, kind}
	var f *flight
	for range snapTries {
		gen := s.Attention.Snapshot(a.Name).Gen
		rev, revErr := a.Revision(ctx)
		if revErr == nil {
			s.scans.mu.Lock()
			c, ok := s.scans.done[key]
			s.scans.mu.Unlock()
			if ok && c.rev == rev && c.gen == gen {
				return c.val, true, nil
			}
		}
		s.scans.mu.Lock()
		f = s.scans.flying[key]
		joined := f != nil
		if f == nil {
			f = &flight{done: make(chan struct{})}
			if s.scans.flying == nil {
				s.scans.flying = map[scanKey]*flight{}
			}
			s.scans.flying[key] = f
			go s.fly(a, kind, f)
		}
		s.scans.mu.Unlock()
		if joined && s.scans.joined != nil {
			s.scans.joined(key)
		}
		select {
		case <-f.done:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
		if f.err != nil || !f.stable || f.gen == gen && (revErr != nil || f.rev == rev) {
			return f.val, f.stable, f.err
		}
	}
	return f.val, false, nil
}

func (s *Server) fly(a notmuch.Account, kind scanKind, f *flight) {
	key := scanKey{a.Name, kind}
	ctx, cancel := context.WithTimeout(context.Background(), s.scans.timeout)
	defer cancel()
	for range snapTries {
		snap := s.Attention.Snapshot(a.Name)
		rev, err := a.Revision(ctx)
		if err != nil {
			f.err = err
			break
		}
		s.scans.runs.Add(1)
		var val any
		if kind == scanInbox {
			val, err = s.readInbox(ctx, a, snap)
		} else {
			val, err = s.readUnread(ctx, a, snap)
		}
		if err != nil {
			f.err = err
			break
		}
		f.val = val
		if s.scans.afterRead != nil {
			s.scans.afterRead(key)
		}
		after := s.Attention.Snapshot(a.Name)
		if rev2, err := a.Revision(ctx); err == nil && rev2 == rev && after.Gen == snap.Gen && after.Sorted == snap.Sorted {
			// An unsorted snapshot has no verdicts to read: never kept.
			f.stable, f.rev, f.gen = snap.Sorted, rev, snap.Gen
			if f.stable {
				s.scans.mu.Lock()
				if s.scans.done == nil {
					s.scans.done = map[scanKey]scanned{}
				}
				s.scans.done[key] = scanned{rev, snap.Gen, val}
				s.scans.mu.Unlock()
			}
			break
		}
	}
	if f.err == nil && !f.stable {
		log.Printf("attention %s: the mail or its verdicts kept changing during a scan", a.Name)
	}
	s.scans.mu.Lock()
	delete(s.scans.flying, key)
	s.scans.mu.Unlock()
	close(f.done)
}

// inboxSnap is an account's inbox, newest first, each thread with its
// level: the highest among its inbox messages (the search's matched ids),
// an unjudged one counting as today. over: the inbox is over snapBound,
// and cut is then the date of the oldest thread kept (0 for an undated
// one, so only over says the inbox was cut): older mail isn't sorted, and
// none of the three lists shows it. later is how many of threads are at
// later: the status's laterThreads. laterUnread: one of them is unread,
// as its row in Later is drawn.
type inboxSnap struct {
	threads []notmuch.ThreadSummary
	levels  []attention.Level
	over    bool
	cut     int64
	later   int

	laterUnread bool
}

func (s *Server) readInbox(ctx context.Context, a notmuch.Account, snap attention.Snapshot) (*inboxSnap, error) {
	out, bound := &inboxSnap{}, s.scans.bound
	seen := map[string]bool{}
	// Mail arriving between chunks shifts the list, so a chunk can repeat
	// threads and the offset reach the bound with fewer threads than it.
	// The scan ends there all the same (fly's revision check reads it
	// again), and never asks for a limit of zero, which notmuch reads as
	// none.
scan:
	for offset := 0; offset <= bound; {
		// One past the bound says whether there is more.
		n := min(s.scans.chunk, bound+1-offset)
		ts, err := a.Search(ctx, "tag:inbox", notmuch.SearchOpts{Limit: n, Offset: offset})
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			if !seen[t.Thread] {
				seen[t.Thread] = true
				out.threads = append(out.threads, t)
				out.levels = append(out.levels, snap.Highest(matchedIDs(t.Query[0])))
			}
		}
		offset += len(ts)
		if len(out.threads) > bound {
			out.threads, out.levels = out.threads[:bound], out.levels[:bound]
			out.over, out.cut = true, out.threads[bound-1].Timestamp
			log.Printf("attention %s: the inbox is over %d threads; older ones aren't sorted", a.Name, bound)
			break scan
		}
		if len(ts) < n {
			break
		}
	}
	for i, l := range out.levels {
		if l == attention.Later {
			out.later++
			out.laterUnread = out.laterUnread || slices.Contains(out.threads[i].Tags, "unread")
		}
	}
	return out, nil
}

// pick is the snapshot's threads at one of levels in the lists' order
// (listOrder), at most limit, with their levels. The whole order is applied
// before the prefix is taken: a prefix cut by time alone would drop a now
// thread older than the page's today ones.
func (in *inboxSnap) pick(levels []attention.Level, limit int) ([]notmuch.ThreadSummary, []attention.Level) {
	var at []int
	for i, l := range in.levels {
		if slices.Contains(levels, l) {
			at = append(at, i)
		}
	}
	slices.SortStableFunc(at, func(a, b int) int {
		return listOrder(in.levels[a], in.levels[b], in.threads[a], in.threads[b], 0)
	})
	at = at[:min(limit, len(at))]
	ts, ls := make([]notmuch.ThreadSummary, len(at)), make([]attention.Level, len(at))
	for j, i := range at {
		ts[j], ls[j] = in.threads[i], in.levels[i]
	}
	return ts, ls
}

// listOrder is every list's order (docs/inbox.md, 2): on Inbox the threads
// at now, then the rest, each newest first; then account (byAccount, the
// accounts' order of a and b compared), then thread. Any level but now,
// none included (an unsorted account's thread), is in the second part, so
// a list of one level, or of none, is by time alone.
func listOrder(la, lb attention.Level, a, b notmuch.ThreadSummary, byAccount int) int {
	return cmp.Or(
		cmp.Compare(section(la), section(lb)),
		cmp.Compare(b.Timestamp, a.Timestamp),
		byAccount,
		strings.Compare(a.Thread, b.Thread),
	)
}

// section is the part of Inbox a thread's level puts it in: 0 now, 1
// today, an unsorted account's or another list's thread included.
func section(l attention.Level) int {
	if l == attention.Now {
		return 0
	}
	return 1
}

// foldRow is Later's or Noise's entry in the phone's snapshot
// (snapshot.go; no page draws it since docs/inbox.md, 6): the list, the
// first authors of its newest threads, and how many threads it holds
// (Count, "1,234"; More, some inbox was over snapBound, so the list holds
// what was sorted and there may be more; Unread, one of them is unread).
type foldRow struct {
	View, Name, Href string
	Authors          string
	Count            string
	More             bool
	Unread           bool
}

// foldAuthors is how many of a folded list's newest threads name their
// first author.
const foldAuthors = 3

// fold is the snapshot's Later and Noise: each from the snapshots
// Inbox's rows came from (snaps, by account), so the two agree,
// counting every thread in the list, read or not. A list with nothing has
// no entry.
func (s *Server) fold(snaps map[string]*inboxSnap, selves map[string]self) []foldRow {
	var out []foldRow
	for _, f := range []struct {
		level      attention.Level
		view, name string
	}{{attention.Later, "later", "Later"}, {attention.Never, "noise", "Noise"}} {
		n, more, unread := 0, false, false
		var newest []notmuch.ThreadSummary
		for _, a := range s.Accounts {
			in := snaps[a.Name]
			if in == nil {
				continue
			}
			more = more || in.over
			for i, l := range in.levels {
				if l == f.level {
					n++
					unread = unread || slices.Contains(in.threads[i].Tags, "unread")
				}
			}
			ts, _ := in.pick([]attention.Level{f.level}, foldAuthors)
			newest = append(newest, ts...)
		}
		if n == 0 {
			continue
		}
		slices.SortStableFunc(newest, func(a, b notmuch.ThreadSummary) int {
			return listOrder(f.level, f.level, a, b, cmp.Compare(s.order[a.Account], s.order[b.Account]))
		})
		var names []string
		for _, t := range newest[:min(foldAuthors, len(newest))] {
			if all := authorList(t.Authors, selves[t.Account]); len(all) > 0 && !slices.Contains(names, all[0]) {
				names = append(names, all[0])
			}
		}
		out = append(out, foldRow{View: f.view, Name: f.name, Href: "/" + f.view, Authors: strings.Join(names, ", "), Count: commas(n), More: more, Unread: unread})
	}
	return out
}

// unreadTally is an account's unread inbox by attention: each unread
// thread once, at the highest level among its unread inbox messages, so
// the four add up to the account's unread count; and its threads at now,
// newest first, for nowSenders.
type unreadTally struct {
	counts AttentionCounts
	now    []notmuch.ThreadSummary
}

func (s *Server) readUnread(ctx context.Context, a notmuch.Account, snap attention.Snapshot) (*unreadTally, error) {
	ts, err := a.Search(ctx, unreadQuery, notmuch.SearchOpts{})
	if err != nil {
		return nil, err
	}
	t := &unreadTally{}
	for _, th := range ts { // newest first
		l := snap.Highest(matchedIDs(th.Query[0]))
		t.counts.add(l, 1)
		if l == attention.Now && len(t.now) < statusSenders {
			t.now = append(t.now, th)
		}
	}
	return t, nil
}

// ---- the account view ----------------------------------------------------

// AttentionView is an account's attention in the account view: Mode is
// "rules" (the user's rules and the header rules alone) or the configured
// model's name ("claude", "exec"); Health is the engine's closed
// vocabulary (attention.Health), absent while ok; Model is the model's
// state, absent while ok and with the rules alone; Notes, with a model
// only, whether the owner's notes are in use. The view has no attention
// at all while it is off for the account. Every value is an enum or a
// boolean: never a program's path, the notes' text, or anything a run
// printed.
type AttentionView struct {
	Mode   string     `json:"mode"`
	Health string     `json:"health,omitempty"`
	Model  *ModelView `json:"model,omitempty"`
	Notes  *NotesView `json:"notes,omitempty"`
}

// NotesView is whether a model reads the owner's notes (attention.txt):
// Used, or, when the file was refused, Reason, a model.NotesCode. Neither:
// there are none.
type NotesView struct {
	Used   bool   `json:"used"`
	Reason string `json:"reason,omitempty"`
}

// ModelView is a model that isn't ok: State waiting, capped or disabled
// (attention.ModelState), and with waiting and disabled the Reason, a
// model.Code.
type ModelView struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// The modes, a closed set.
const (
	AttentionRules  = "rules"
	AttentionClaude = "claude"
	AttentionExec   = "exec"
)

func (s *Server) attentionView(account string) *AttentionView {
	if s.Attention == nil {
		return nil
	}
	h := s.Attention.Health(account)
	if h == attention.HealthOff {
		return nil
	}
	v := &AttentionView{Mode: AttentionRules}
	switch m := s.Attention.Model(account); m {
	case AttentionClaude, AttentionExec:
		v.Mode = m
		switch ms := s.Attention.ModelStatus(account); ms.State {
		case attention.ModelWaiting, attention.ModelDisabled:
			v.Model = &ModelView{State: string(ms.State), Reason: string(ms.Reason)}
		case attention.ModelCapped:
			v.Model = &ModelView{State: string(ms.State)}
		}
		n := s.Attention.Notes(account)
		v.Notes = &NotesView{Used: n.Used, Reason: string(n.Reason)}
	}
	if h != attention.HealthOK {
		v.Health = string(h)
	}
	return v
}

// ---- the bar ---------------------------------------------------------------

// AttentionCounts is status.json's attention: unread inbox threads by the
// highest attention among each one's unread inbox messages (an unjudged
// one counting as today), so the four add up to the unread count.
type AttentionCounts struct {
	Now   int `json:"now"`
	Today int `json:"today"`
	Later int `json:"later"`
	Never int `json:"never"`
}

func (c *AttentionCounts) add(l attention.Level, n int) {
	switch l {
	case attention.Now:
		c.Now += n
	case attention.Later:
		c.Later += n
	case attention.Never:
		c.Never += n
	default:
		c.Today += n
	}
}

func (c *AttentionCounts) sum(o AttentionCounts) {
	c.Now += o.Now
	c.Today += o.Today
	c.Later += o.Later
	c.Never += o.Never
}

// nowSenders is the first names of the newest threads at now, across
// accounts, at most statusSenders, each once.
func nowSenders(threads []notmuch.ThreadSummary) []string {
	slices.SortStableFunc(threads, func(a, b notmuch.ThreadSummary) int { return cmp.Compare(b.Timestamp, a.Timestamp) })
	out := []string{}
	for _, t := range threads {
		if name := firstName(t.Authors); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
		if len(out) == statusSenders {
			break
		}
	}
	return out
}
