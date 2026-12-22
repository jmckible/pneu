package attention

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmckible/pneu/internal/attention/model"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/unsub"
)

// Mail is what attention reads of an account's notmuch database; a
// notmuch.Account is the real one. Headers gives each message's id, date
// and files in one run, so a pass costs one notmuch process however many
// messages it looks at. Message is one message with its body, and Recent
// the newest few a query matches, for a model's input.
type Mail interface {
	Headers(ctx context.Context, query string) ([]notmuch.Message, error)
	Recipients(ctx context.Context, query string) ([]notmuch.AddressEntry, error)
	Message(ctx context.Context, messageID string) (notmuch.Message, error)
	Recent(ctx context.Context, query string, limit int) ([]notmuch.Message, error)
}

// Account is one account with attention on.
type Account struct {
	Name    string
	Maildir string // lieer's mail dir: message files are opened only inside it
	Mail    Mail
	// Model is the account's configured model (config.Attention.Model):
	// "" for the rules alone, config.ModelClaude or config.ModelExec.
	Model string
	// Classifier runs Model (internal/attention/model); nil with a Model
	// set means it couldn't be made at startup, and the model is off
	// until restart, for ModelOff (model.CodeNoBinary if unset).
	Classifier Classifier
	ModelOff   model.Code
	// GitHub are the repository owners whose notifications may be now
	// (config.Attention.GitHub).
	GitHub []string
}

// Notes is the owner's notes as a model reads them: Used when there are
// some, else Reason (a model.NotesCode) when the file was refused. Only
// the fact: never the text.
type Notes struct {
	Used   bool
	Reason model.NotesCode
}

// Options configure an Engine.
type Options struct {
	Dir      string    // the attention directory, Dir(web.StateDir())
	Accounts []Account // those with attention on
	// Own is every configured account's address: never a known
	// correspondent, whatever the user has written to.
	Own      []string
	Verifier *unsub.Verifier // nil: the system resolver's
	// ReadOnly reports an account whose first pull hasn't completed: no
	// pass runs for it.
	ReadOnly func(account string) bool
	// OnChange runs after a pass that changed what a list shows, once per
	// pass. Corrections don't call it: their caller names the threads.
	OnChange func(account string)
	// OnBuzz runs after a pass's commit that gave messages their first
	// verdict with an arrival that buzzes (Verdict.Buzzes), naming them,
	// on the pass's goroutine with no lock held: it must only queue
	// (docs/phone.md "What buzzes"). Nothing else calls it: not a
	// correction, a model's answer, a re-decision or a load.
	OnBuzz func(account string, ids []string)
	// OnHealth runs, on a goroutine of its own, whenever an account's
	// Health changes, whatever changed it: a health that leaves or reaches
	// ok sorts the account's inbox differently with no verdict changed.
	// The health New finds is no change, and isn't reported.
	OnHealth func(account string)
	// OnModel runs, on a goroutine of its own, whenever an account's
	// ModelStatus changes.
	OnModel func(account string)
	// DailyCap bounds the model calls an account makes per UTC day; 0 is
	// the default, DailyCap.
	DailyCap int
	Now      func() time.Time
	// Notes is what became of the owner's notes at startup; the
	// classifiers already hold them.
	Notes Notes
}

// firstPass is how many of the newest inbox messages a pass reaches at
// least; older ones stay unjudged (today) unless a verdict already reaches
// further down. A variable for tests.
var firstPass = 2000

// Bounds of a pass and of a correction.
const (
	// KeepOut is how long a verdict outlives its message's leaving the
	// inbox.
	KeepOut = 30 * 24 * time.Hour
	// MaxCorrect bounds the message ids of one correction.
	MaxCorrect  = 1000
	commitEvery = 200
	// retryFirst is the wait after a verification failed for now; each
	// further failure waits four times as long, MaxTries in all.
	retryFirst = 5 * time.Minute
	// deferMax caps the wait for a pass after one that deferred.
	deferMax = time.Hour
)

// retryFloor keeps a due retry that a pass couldn't take (the account
// read-only, its file unreadable) from spinning the worker, and is the
// first wait after a pass that deferred. A variable for tests.
var retryFloor = 30 * time.Second

var (
	// ErrOff: attention is off for the account, or there is no such account.
	ErrOff = errors.New("attention: off for this account")
	// ErrLocked: another pneu holds the attention directory; nothing here
	// reads or writes verdicts.
	ErrLocked = errors.New("attention: another pneu holds the verdicts")
	// ErrStore: the account's verdict file doesn't read; nothing is written
	// until it does.
	ErrStore = errors.New("attention: the verdict file is unreadable")
	// ErrFull: the user's own verdicts fill the file.
	ErrFull = errors.New("attention: the verdict file is full of the user's verdicts")
	// ErrNoSender: the message has no one sender a rule could bind (not
	// exactly one From mailbox, a List-Id that doesn't parse, or copies
	// that disagree on their headers or their signatures).
	ErrNoSender = errors.New("attention: no single sender to bind a rule to")
)

// Engine holds every attention-on account's verdicts and runs their passes.
type Engine struct {
	dir      string
	verifier *unsub.Verifier
	own      map[string]bool
	readOnly func(string) bool
	onChange func(string)
	onBuzz   func(string, []string)
	onHealth func(string)
	onModel  func(string)
	dailyCap int
	now      func() time.Time
	// start is the clock at New: mail whose files are older never arrives.
	start time.Time
	notes Notes
	accts map[string]*acct
	// lock is the directory's daemon.lock, held for the engine's life; nil
	// when another process has it, and then nothing runs.
	lock *os.File
	// beforeCommit runs before a pass takes the account's mutex to commit;
	// tests only.
	beforeCommit func(account string)
}

type acct struct {
	name    string
	maildir string
	mail    Mail
	model   string
	github  map[string]bool
	owners  string // ownersPrint(github)
	kick    chan struct{}
	// stale: the known set is reread before its next use (Kick sets it).
	stale atomic.Bool
	known map[string]bool // the worker's alone
	quiet quiet

	mu       sync.Mutex
	file     File
	storeErr bool
	writeErr bool
	mailErr  bool
	fullErr  bool
	// gen moves on with every change to the account's verdicts in memory
	// (a load or a write), for readers that cache what they decide.
	gen uint64
	// health is the last Health reported to OnHealth (noteLocked), at
	// first the one New found.
	health Health

	// The model's (modelrun.go). cls and modelKick are fixed at New; the
	// rest is under mu.
	cls       Classifier
	modelKick chan struct{}
	calls     calls
	callsErr  bool // the ledger didn't read: nothing is sent until it does
	// queue is the inbox's messages a model may judge, newest first, as of
	// the last pass; each is checked again when its turn comes.
	queue []string
	// off: the backend is off until the daemon restarts (no binary at
	// startup, or a run that failed an isolation check).
	off model.Code
	// backoff, until, failed: after a failed call nothing is sent until
	// until; backoff doubles from backoffFirst to backoffMax and a success
	// clears it.
	backoff  time.Duration
	until    time.Time
	failed   model.Code
	reported ModelStatus // the last ModelStatus OnModel heard of
	// mailWait: messages whose mail didn't read from the database for
	// their turn, each held until its own backoff ends (modelrun.go).
	mailWait map[string]mailWait
	// dirty: an answer was written that no OnChange has reported yet
	// (modelBatch).
	dirty atomic.Bool
}

// New takes the attention directory's lock and loads each account's
// verdicts. Without the lock (another pneu has it) attention is off
// everywhere with HealthLocked. An account whose file doesn't read is kept
// with HealthStore, and its next pass tries again. Close releases the lock.
func New(o Options) *Engine {
	e := &Engine{dir: o.Dir, verifier: o.Verifier, own: map[string]bool{}, readOnly: o.ReadOnly,
		onChange: o.OnChange, onBuzz: o.OnBuzz, onHealth: o.OnHealth, onModel: o.OnModel, dailyCap: o.DailyCap, now: o.Now, notes: o.Notes, accts: map[string]*acct{}}
	if e.dailyCap <= 0 {
		e.dailyCap = DailyCap
	}
	if e.verifier == nil {
		e.verifier = unsub.NewVerifier()
	}
	if e.now == nil {
		e.now = time.Now
	}
	e.start = e.now()
	for _, a := range o.Own {
		e.own[lowerASCII(a)] = true
	}
	for _, a := range o.Accounts {
		ac := &acct{name: a.Name, maildir: a.Maildir, mail: a.Mail, model: a.Model, kick: make(chan struct{}, 1), health: HealthOK,
			modelKick: make(chan struct{}, 1), calls: calls{}, github: map[string]bool{}}
		for _, o := range a.GitHub {
			ac.github[strings.ToLower(o)] = true
		}
		ac.owners = ownersPrint(ac.github)
		if a.Model != "" {
			ac.cls = a.Classifier
			if ac.cls == nil {
				ac.off = cmp.Or(a.ModelOff, model.CodeNoBinary)
			}
		}
		ac.stale.Store(true)
		e.accts[a.Name] = ac
	}
	lock, err := lockDir(e.dir)
	if err != nil {
		log.Printf("attention: off: %v", err)
		return e
	}
	e.lock = lock
	for _, a := range e.accts {
		a.mu.Lock()
		e.loadLocked(a)
		if a.cls != nil {
			e.loadCallsLocked(a)
		}
		// Where the account starts, not a change: no callback runs before
		// New returns, when its caller doesn't hold the engine yet.
		a.health, a.reported = e.healthLocked(a), e.modelStatusLocked(a, e.now())
		a.mu.Unlock()
	}
	return e
}

// Close releases the directory's lock; the engine must not run after.
func (e *Engine) Close() {
	if e.lock != nil {
		e.lock.Close()
	}
}

func (e *Engine) loadLocked(a *acct) bool {
	f, err := load(e.dir, a.name)
	if err != nil {
		if !a.storeErr {
			log.Printf("attention %s: %v", a.name, err)
		}
		a.storeErr = true
		return false
	}
	a.file, a.storeErr = f, false
	a.gen++
	return true
}

// Run runs each account's passes until ctx ends: on a kick, when a
// verification that failed for now is due again, and after a pass that
// deferred a message (errDefer): retryFloor first, doubling to deferMax
// while passes keep deferring.
func (e *Engine) Run(ctx context.Context) {
	if e.lock == nil {
		return
	}
	var wg sync.WaitGroup
	for _, a := range e.accts {
		if a.cls != nil {
			wg.Go(func() { e.runModel(ctx, a) })
		}
		wg.Go(func() {
			var again time.Duration // after a pass that deferred
			for {
				var due <-chan time.Time
				var t *time.Timer
				wait := again
				if at := a.nextRetry(); !at.IsZero() {
					if r := max(at.Sub(e.now()), retryFloor); wait == 0 || r < wait {
						wait = r
					}
				}
				if wait > 0 {
					t = time.NewTimer(wait)
					due = t.C
				}
				select {
				case <-ctx.Done():
				case <-a.kick:
				case <-due:
				}
				if t != nil {
					t.Stop()
				}
				if ctx.Err() != nil {
					return
				}
				switch deferred, whole := e.pass(ctx, a); {
				case deferred || !whole && again > 0:
					again = min(max(2*again, retryFloor), deferMax)
				case whole:
					again = 0
				}
			}
		})
	}
	wg.Wait()
}

// nextRetry is the earliest due retry among the inbox's verdicts.
func (a *acct) nextRetry() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	var next time.Time
	for _, v := range a.file.Verdicts {
		if !v.Retry.IsZero() && v.Out.IsZero() && (next.IsZero() || v.Retry.Before(next)) {
			next = v.Retry
		}
	}
	return next
}

// Kick asks for a pass on the account, after a sync that changed
// something or a write that can return mail to the inbox; kicks coalesce.
// Its known correspondents are reread before their next use.
func (e *Engine) Kick(account string) {
	if a, ok := e.accts[account]; ok {
		a.stale.Store(true)
		poke(a)
	}
}

// KickAll kicks every account.
func (e *Engine) KickAll() {
	for name := range e.accts {
		e.Kick(name)
	}
}

func poke(a *acct) { signal(a.kick) }

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// On reports whether attention is on for the account: configured, and
// this process holds the verdicts.
func (e *Engine) On(account string) bool {
	_, ok := e.accts[account]
	return ok && e.lock != nil
}

// Model is the account's configured model: "" for the rules alone, or
// the backend's name (config.ModelClaude, config.ModelExec).
func (e *Engine) Model(account string) string {
	if a, ok := e.accts[account]; ok {
		return a.model
	}
	return ""
}

// Notes is what became of the owner's notes, for an account with a model;
// nothing for one without.
func (e *Engine) Notes(account string) Notes {
	if a, ok := e.accts[account]; ok && a.model != "" {
		return e.notes
	}
	return Notes{}
}

// Snapshot is one account's verdicts as of one moment, read under one
// lock: whether its inbox is sorted by them (On, and Health ok), its
// generation, and the verdicts themselves. A reader caches what it works
// out from a snapshot until the generation moves. The verdict map is
// never written once it is the account's (every change clones it), so a
// snapshot shares it.
type Snapshot struct {
	Sorted bool
	Gen    uint64
	level  func(id string) (Level, bool)
}

// MakeSnapshot is a snapshot of the given verdicts, for a fake engine.
func MakeSnapshot(sorted bool, gen uint64, levels map[string]Level) Snapshot {
	return Snapshot{Sorted: sorted, Gen: gen, level: func(id string) (Level, bool) { l, ok := levels[id]; return l, ok }}
}

// Snapshot is the account's snapshot; off or unreadable, an unsorted one
// with no verdicts.
func (e *Engine) Snapshot(account string) Snapshot {
	a, ok := e.accts[account]
	if !ok || e.lock == nil {
		return Snapshot{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	snap := Snapshot{Sorted: e.healthLocked(a) == HealthOK, Gen: a.gen}
	if !a.storeErr {
		verdicts := a.file.Verdicts
		snap.level = func(id string) (Level, bool) { v, ok := verdicts[id]; return v.Attention, ok }
	}
	return snap
}

// Highest is the highest attention among the messages, an unjudged one
// counting as Today: a thread's attention, from its inbox messages' ids.
// No verdicts (attention off, the file unreadable) or no ids, it is Today.
func (s Snapshot) Highest(ids []string) Level {
	if s.level == nil || len(ids) == 0 {
		return Today
	}
	best := Never
	for _, id := range ids {
		l, ok := s.level(id)
		if !ok {
			l = Today
		}
		if l.rank() > best.rank() {
			best = l
		}
	}
	return best
}

// Health is the account's state.
func (e *Engine) Health(account string) Health {
	a, ok := e.accts[account]
	switch {
	case !ok:
		return HealthOff
	case e.lock == nil:
		return HealthLocked
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return e.healthLocked(a)
}

// noteLocked reports a change of the account's health to OnHealth.
func (e *Engine) noteLocked(a *acct) {
	if h := e.healthLocked(a); h != a.health {
		a.health = h
		if e.onHealth != nil {
			go e.onHealth(a.name)
		}
	}
}

func (e *Engine) healthLocked(a *acct) Health {
	switch {
	case a.storeErr:
		return HealthStore
	case a.writeErr:
		return HealthWrite
	case a.fullErr:
		return HealthFull
	case a.mailErr:
		return HealthMail
	}
	return HealthOK
}

// Verdict is the message's verdict, if it has one.
func (e *Engine) Verdict(account, id string) (Verdict, bool) {
	a, ok := e.accts[account]
	if !ok || e.lock == nil {
		return Verdict{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.storeErr {
		return Verdict{}, false
	}
	v, ok := a.file.Verdicts[id]
	return v, ok
}

// BuzzCheck is a mail notification's last word from attention
// (docs/phone.md "As built: step 5b"), all under the account's lock: the
// account healthy and sorted, the message's verdict Buzzes, judged from
// exactly files (its file names as the database gives them now, which a
// sync may have changed under the same Message-ID) and under the rules
// as they stand. A verdict from an older rules revision is refused, not
// decided again here: deciding means verifying signatures and reading
// mail, never under this lock, and the pass that follows a rule change
// re-decides it; losing the buzz in that window is the accepted cost.
func (e *Engine) BuzzCheck(account, id string, files []string) bool {
	a, ok := e.accts[account]
	if !ok || e.lock == nil || len(files) == 0 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.storeErr || e.healthLocked(a) != HealthOK {
		return false
	}
	v, ok := a.file.Verdicts[id]
	return ok && v.Buzzes() && v.Files == fileKey(files) && v.Rev == a.file.Revision
}

// Highest is the highest attention among the messages, an unjudged one
// counting as Today: a thread's attention, from its inbox messages' ids.
// With attention off or the file unreadable it is Today, so the thread
// shows in Inbox.
func (e *Engine) Highest(account string, ids []string) Level {
	return e.Snapshot(account).Highest(ids)
}

// writeLocked makes next the account's file, on disk first, evicting
// automatic verdicts if it is over the cap (evict). A failure after the
// rename is a write: the disk has next, so memory takes it too, and the
// health says the write was incomplete.
func (e *Engine) writeLocked(a *acct, next File) error {
	_, err := e.writeEvicting(a, next)
	return err
}

// writeEvicting is writeLocked, saying how many verdicts eviction dropped
// to make room.
func (e *Engine) writeEvicting(a *acct, next File) (int, error) {
	evicted, err := evict(&next)
	if err != nil {
		if !a.fullErr {
			log.Printf("attention %s: %v", a.name, err)
		}
		a.fullErr = true
		e.noteLocked(a)
		return 0, err
	}
	a.fullErr = false
	// A verdict dropped within the hour of its making may be inside its
	// message's half hour: if the message came back it would look new.
	now := e.now()
	var dropped []string
	for id, v := range a.file.Verdicts {
		if _, ok := next.Verdicts[id]; !ok && now.Sub(v.At) < QuietFor {
			dropped = append(dropped, id)
		}
	}
	a.quiet.add(dropped, now)
	err = save(e.dir, a.name, next)
	var renamed *renamedError
	if errors.As(err, &renamed) {
		log.Printf("attention %s: %v", a.name, err)
		a.file, a.writeErr = next, true
		a.gen++
		e.noteLocked(a)
		return evicted, nil
	}
	if err != nil {
		if !a.writeErr {
			log.Printf("attention %s: %v", a.name, err)
		}
		a.writeErr = true
		e.noteLocked(a)
		return 0, err
	}
	a.file, a.writeErr = next, false
	a.gen++
	e.noteLocked(a)
	return evicted, nil
}

// evict brings f under the verdict cap by dropping automatic verdicts:
// those out of the inbox first, longest out first, then the oldest made.
// A user's verdict and the rules are never dropped; when they alone are
// over the cap, ErrFull. It returns how many it dropped.
func evict(f *File) (int, error) {
	over := len(f.Verdicts) - maxVerdicts
	if over <= 0 {
		return 0, nil
	}
	type entry struct {
		id string
		v  Verdict
	}
	var auto []entry
	for id, v := range f.Verdicts {
		if v.By != ByUser {
			auto = append(auto, entry{id, v})
		}
	}
	if len(auto) < over {
		return 0, ErrFull
	}
	slices.SortFunc(auto, func(x, y entry) int {
		xo, yo := !x.v.Out.IsZero(), !y.v.Out.IsZero()
		switch {
		case xo != yo && xo:
			return -1
		case xo != yo:
			return 1
		case xo:
			if c := x.v.Out.Compare(y.v.Out); c != 0 {
				return c
			}
		}
		return cmp.Or(x.v.At.Compare(y.v.At), strings.Compare(x.id, y.id))
	})
	for _, en := range auto[:over] {
		delete(f.Verdicts, en.id)
	}
	return over, nil
}

// --- the pass ----------------------------------------------------------

// candidate is a message a pass decides: unjudged (expect nil), or
// carrying an automatic verdict that is due again: its files changed, the
// rules moved on, or a retry is due. revOnly: the rules moved on, but the
// verdict didn't come from a rule; unless one matches now, only its rev
// moves.
type candidate struct {
	id      string
	expect  *Verdict
	revOnly bool
	// arrive: unjudged and not quiet, with the clock not behind the
	// engine's start, so (unless it is kept) its files' time decides
	// whether it arrived.
	arrive bool
	// owners: the verdict was decided before the GitHub owners or the
	// rules for GitHub's mail last changed, so GitHub's mail is decided
	// again in full.
	owners bool
	// bumped: that change is all that moved the revision since the
	// verdict, so a user's rule over other mail is as it was.
	bumped bool
}

type decided struct {
	id      string
	expect  *Verdict
	v       Verdict
	visible bool // the change shows in a list
}

// inboxMessage is one inbox message as the pass sees it; read: it has no
// unread tag.
type inboxMessage struct {
	id    string
	files []string
	key   string // fileKey(files)
	read  bool
}

// inbox reads the account's inbox, newest first.
func (a *acct) inbox(ctx context.Context) ([]inboxMessage, error) {
	msgs, err := a.mail.Headers(ctx, "tag:inbox")
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(msgs, func(x, y notmuch.Message) int {
		return cmp.Or(cmp.Compare(y.Timestamp, x.Timestamp), strings.Compare(x.ID, y.ID))
	})
	out := make([]inboxMessage, 0, len(msgs))
	seen := map[string]bool{}
	for _, m := range msgs {
		if !m.Match || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		out = append(out, inboxMessage{id: m.ID, files: m.Filename, key: fileKey(m.Filename), read: !slices.Contains(m.Tags, "unread")})
	}
	return out, nil
}

// pass is docs/attention.md "The pass": stamp or drop the verdicts of mail
// out of the inbox, judge the unjudged inbox messages newest first, and
// judge again the automatic verdicts that are due. It only reads mail.
// deferred: it left a message undecided for errDefer; whole: it reached
// the end of the inbox.
func (e *Engine) pass(ctx context.Context, a *acct) (deferred, whole bool) {
	if e.lock == nil || (e.readOnly != nil && e.readOnly(a.name)) {
		return
	}
	a.mu.Lock()
	ok := !a.storeErr || e.loadLocked(a)
	e.noteLocked(a)
	a.mu.Unlock()
	if !ok {
		return
	}
	inbox, err := a.inbox(ctx)
	if err != nil {
		e.mailFailed(ctx, a, err)
		return
	}
	byID := make(map[string]inboxMessage, len(inbox))
	for _, m := range inbox {
		byID[m.id] = m
	}
	now := e.now()
	cands, rev, rules, err := e.plan(a, inbox, now)
	if err != nil {
		return
	}
	j := e.judgeFor(a, rules, rev, now)

	changed := false
	var pending []decided
	flush := func() error {
		if len(pending) == 0 {
			return nil
		}
		e.recheck(ctx, a, pending)
		c, buzz, err := e.commit(a, rev, pending)
		pending = nil
		changed = changed || c
		if len(buzz) > 0 && e.onBuzz != nil {
			e.onBuzz(a.name, buzz)
		}
		return err
	}
	defer func() { e.changed(a, changed) }()
	for _, c := range cands {
		if ctx.Err() != nil {
			return
		}
		im := byID[c.id]
		d, ok, err := e.decideOne(ctx, j, a, c, im, now)
		if errors.Is(err, errDefer) {
			// One unreadable notice mustn't fail the account: it keeps the
			// verdict it has and comes round again (Run).
			log.Printf("attention %s: %v", a.name, errDefer)
			deferred = true
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				e.mailFailed(ctx, a, err)
			}
			flush()
			return
		}
		if !ok {
			continue
		}
		pending = append(pending, d)
		if len(pending) >= commitEvery {
			if err := flush(); err != nil {
				return
			}
		}
	}
	if err := flush(); err != nil {
		return
	}
	a.mu.Lock()
	a.mailErr = false
	e.noteLocked(a)
	e.queueLocked(a, inbox)
	a.mu.Unlock()
	if a.cls != nil {
		signal(a.modelKick)
	}
	return deferred, true
}

// judgeFor is what a pass decides account a's mail with, under rules at
// rev.
func (e *Engine) judgeFor(a *acct, rules []Rule, rev uint64, now time.Time) judge {
	return judge{verifier: e.verifier, rules: rules, rev: rev, now: now, github: a.github,
		own:   func(addr string) bool { return e.own[addr] },
		known: func(ctx context.Context, addr string) (bool, error) { return e.known(ctx, a, addr) },
		text:  func(ctx context.Context, id, files string) (string, error) { return e.text(ctx, a, id, files) }}
}

// text is judge.text for account a.
func (e *Engine) text(ctx context.Context, a *acct, id, files string) (string, error) {
	msg, err := a.mail.Message(ctx, id)
	if err != nil {
		return "", err
	}
	// fileKey compacts names alike: the count is checked as well.
	if len(msg.Filename) != 1 || fileKey(msg.Filename) != files {
		return "", errLeft
	}
	if p := notmuch.PlainPart(msg.Body); p != nil {
		return p.Content, nil
	}
	return "", nil
}

// decideOne judges one candidate from its files; ok false when there is
// nothing to commit (a file gone, or nothing changed). errDefer: its
// text didn't read.
func (e *Engine) decideOne(ctx context.Context, j judge, a *acct, c candidate, im inboxMessage, now time.Time) (decided, bool, error) {
	m, err := readMessage(a.maildir, im.files)
	if err != nil {
		return decided{}, false, nil // gone under a pull: it comes round again
	}
	defer m.close()
	if c.revOnly || c.bumped {
		github := c.owners && m.h.From != "" && m.h.domain() == "github.com"
		if _, ruled := matchRule(j.rules, m.h); !github && (c.bumped || !ruled) {
			v := *c.expect
			v.Rev = j.rev
			return decided{c.id, c.expect, v, false}, true, nil
		}
	}
	// Read when first judged is kept; a verdict carries it from then on,
	// and a message read since keeps whatever it was given.
	kept := im.read
	if c.expect != nil {
		kept = c.expect.Kept
	}
	v, temporary, err := j.decide(ctx, c.id, m, kept)
	if err != nil {
		return decided{}, false, err
	}
	// A rule says where mail goes, not what it is: one whose headers name
	// no kind keeps the kind of the verdict it replaces (a model's, a
	// header rule's, or its own from the last pass), so the why-line and
	// the usual Archive or Trash still know it. Undone, the rule's verdict
	// is replaced by one not Ruled, which takes nothing over.
	if p := c.expect; p != nil && v.Ruled && v.Kind == KindNone {
		v.Kind = p.Kind
	}
	// An arrival is set at first sight; after that a verdict carries it,
	// and it goes if the message's files change so that it no longer
	// stands. It is never added later.
	var arrived time.Time
	switch {
	case c.expect != nil:
		arrived = c.expect.Arrived
		if !arrived.IsZero() && im.key != c.expect.Files && !e.stillArrived(m, len(im.files), arrived) {
			arrived = time.Time{}
		}
	case c.arrive && !kept:
		arrived = m.arrival(len(im.files), e.start, e.now())
	}
	v.Files = im.key
	if temporary {
		v.Tries = 1
		if p := c.expect; p != nil && p.Tries > 0 && p.Files == im.key {
			v.Tries = min(p.Tries+1, MaxTries)
		}
		if v.Tries < MaxTries {
			v.Retry = now.Add(retryFirst << (2 * (v.Tries - 1)))
		}
	}
	if p := c.expect; p != nil && p.By == ByModel && !v.Final {
		// The model's answer stands over a decision it was asked to
		// replace; only one of the user's rules or a final header rule
		// takes its place.
		// The verification state is the new decision's: a check that
		// failed for now is retried, and may still make it final.
		keep := *p
		keep.Files, keep.Rev, keep.Tries, keep.Retry = im.key, j.rev, v.Tries, v.Retry
		v = keep
	}
	v.Arrived = arrived
	if p := c.expect; p != nil {
		if v.same(*p) {
			v.At = p.At
		}
		if v.equal(*p) {
			return decided{}, false, nil
		}
	}
	return decided{c.id, c.expect, v, c.expect == nil || !v.same(*c.expect)}, true, nil
}

func (e *Engine) changed(a *acct, changed bool) {
	if changed && e.onChange != nil {
		e.onChange(a.name)
	}
}

func (e *Engine) mailFailed(ctx context.Context, a *acct, err error) {
	if ctx.Err() != nil {
		return
	}
	log.Printf("attention %s: %v", a.name, err)
	a.mu.Lock()
	a.mailErr = true
	e.noteLocked(a)
	a.mu.Unlock()
}

// plan, under the account's mutex: stamps verdicts whose message has left
// the inbox, drops those out for KeepOut, and lists what to decide with
// the rules and their revision as they stand. New mail is admitted only
// while the inbox's verdicts are under the cap, so eviction never makes
// work for the next pass.
func (e *Engine) plan(a *acct, inbox []inboxMessage, now time.Time) ([]candidate, uint64, []Rule, error) {
	in := make(map[string]bool, len(inbox))
	for _, m := range inbox {
		in[m.id] = true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.storeErr {
		return nil, 0, nil, ErrStore
	}
	next := a.file.clone()
	dirty := false
	if next.Owners != a.owners || next.HeaderRules != HeaderRules {
		// The GitHub owners or the rules for GitHub's mail changed: a new
		// revision, which every automatic verdict is behind, and GitHub's
		// mail decided again under it.
		next.Revision++
		next.Owners, next.OwnersRev, next.HeaderRules = a.owners, next.Revision, HeaderRules
		dirty = true
	}
	for id, v := range next.Verdicts {
		switch {
		case in[id] && !v.Out.IsZero():
			v.Out = time.Time{}
		case in[id]:
			continue
		case v.Out.IsZero():
			v.Out = now
		case now.Sub(v.Out) >= KeepOut:
			delete(next.Verdicts, id)
			dirty = true
			continue
		default:
			continue
		}
		next.Verdicts[id] = v
		dirty = true
	}
	if dirty {
		if err := e.writeLocked(a, next); err != nil {
			return nil, 0, nil, err
		}
	}
	verdicts, rev := a.file.Verdicts, a.file.Revision
	arrivals := !now.Before(e.start)
	window := min(len(inbox), firstPass)
	held := 0 // verdicts eviction won't take: the inbox's, and the user's
	for i, m := range inbox {
		if _, ok := verdicts[m.id]; ok {
			window = max(window, i+1)
			held++
		}
	}
	for id, v := range verdicts {
		if v.By == ByUser && !in[id] {
			held++
		}
	}
	room := maxVerdicts - held
	var cands []candidate
	for i, m := range inbox {
		v, has := verdicts[m.id]
		switch {
		case !has:
			if i < window && validID(m.id) && room > 0 {
				arrive := arrivals && !a.quiet.holds(m.id, now)
				cands = append(cands, candidate{id: m.id, arrive: arrive})
				room--
			}
		case v.By == ByUser:
		case v.Files != m.key:
			cands = append(cands, candidate{id: m.id, expect: &v})
		case v.Rev < rev:
			owners := v.Rev < a.file.OwnersRev
			bumped := owners && rev == a.file.OwnersRev && v.Rev == rev-1
			cands = append(cands, candidate{id: m.id, expect: &v, revOnly: !v.Ruled, owners: owners, bumped: bumped})
		case !v.Retry.IsZero() && !now.Before(v.Retry):
			cands = append(cands, candidate{id: m.id, expect: &v})
		}
	}
	return cands, rev, slices.Clone(a.file.Rules), nil
}

// known reports whether addr is one the user has written to, rereading
// the account's sent recipients when a kick has made the set stale.
func (e *Engine) known(ctx context.Context, a *acct, addr string) (bool, error) {
	if a.known == nil || a.stale.Load() {
		a.stale.Store(false)
		list, err := a.mail.Recipients(ctx, "tag:sent")
		if err != nil {
			a.stale.Store(true)
			return false, fmt.Errorf("sent recipients: %w", err)
		}
		set := make(map[string]bool, len(list))
		for _, r := range list {
			if addr := lowerASCII(r.Address); !e.own[addr] {
				set[addr] = true
			}
		}
		a.known = set
	}
	return a.known[addr], nil
}

// commit is A6's rule: under the account's mutex, a decision is written
// only if the rules are at the revision the pass read and the message's
// verdict is still exactly the one it saw (none, or one the pass may
// replace). A user verdict is never replaced, and a model's only replaces
// a verdict that isn't final, or itself. A first verdict's arrival goes
// if the message went quiet meanwhile. It reports whether a list changed,
// and the messages given a first verdict that buzzes, once it is written.
func (e *Engine) commit(a *acct, rev uint64, ds []decided) (bool, []string, error) {
	if e.beforeCommit != nil {
		e.beforeCommit(a.name)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.storeErr || a.file.Revision != rev {
		return false, nil, nil
	}
	next := a.file.clone()
	n, visible := 0, false
	var buzz []string
	now := e.now()
	for _, d := range ds {
		cur, has := next.Verdicts[d.id]
		switch {
		case has != (d.expect != nil):
			continue
		case has && !cur.equal(*d.expect):
			continue
		case has && cur.By == ByUser:
			continue
		case d.v.By == ByModel && has && cur.Final && cur.By != ByModel:
			continue // a pass moving a model verdict's files or rev on is the one exception
		}
		v := d.v
		if !has && !v.Arrived.IsZero() && (now.Before(e.start) || a.quiet.holds(d.id, now)) {
			v.Arrived = time.Time{}
		}
		next.Verdicts[d.id] = v
		n++
		visible = visible || d.visible
		if !has && v.Buzzes() {
			buzz = append(buzz, d.id)
		}
	}
	if n == 0 {
		return false, nil, nil
	}
	if err := e.writeLocked(a, next); err != nil {
		return false, nil, err
	}
	return visible, buzz, nil
}

// --- correction --------------------------------------------------------

// Inverse undoes one correction: for each message, and for the rule, it
// puts back what was there before, but only where what the correction
// installed is still there.
type Inverse struct {
	account  string
	verdicts []priorVerdict
	rule     *priorRule
	evicted  int
}

type priorVerdict struct {
	id        string
	had       bool
	v         Verdict // what was there
	installed Verdict // what the correction put
}

type priorRule struct {
	key       string
	had       bool
	r         Rule // what was there
	installed Rule // what the correction put
}

// Account is the account the correction was made on.
func (inv Inverse) Account() string { return inv.account }

// Evicted is how many automatic verdicts of other messages the
// correction's write dropped to stay under the cap: their messages are
// today again, wherever they are, and the caller can't name them.
func (inv Inverse) Evicted() int { return inv.evicted }

// Messages are the message ids whose verdicts it restores.
func (inv Inverse) Messages() []string {
	out := make([]string, len(inv.verdicts))
	for i, p := range inv.verdicts {
		out[i] = p.id
	}
	return out
}

// Undone is what Apply did. Kept are the messages, and RuleKept the rule,
// that changed again after the correction (another window, a later
// correction): those are left as they are.
type Undone struct {
	Restored []string
	Kept     []string
	Rule     bool // the rule was put back as it was
	RuleKept bool
}

func (e *Engine) acct(account string) (*acct, error) {
	a, ok := e.accts[account]
	switch {
	case !ok:
		return nil, ErrOff
	case e.lock == nil:
		return nil, ErrLocked
	}
	return a, nil
}

// SetUser makes level the user's verdict on each message (the ids a page
// rendered); no pass overwrites it. Each keeps its kind and whether its
// sender was verified.
func (e *Engine) SetUser(account string, ids []string, level Level) (Inverse, error) {
	a, err := e.acct(account)
	if err != nil {
		return Inverse{}, err
	}
	if _, err := ParseLevel(string(level)); err != nil {
		return Inverse{}, err
	}
	if len(ids) == 0 || len(ids) > MaxCorrect {
		return Inverse{}, fmt.Errorf("attention: 1 to %d message ids", MaxCorrect)
	}
	for _, id := range ids {
		if !validID(id) {
			return Inverse{}, errors.New("attention: bad message-id")
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.storeErr {
		return Inverse{}, ErrStore
	}
	now := e.now()
	next := a.file.clone()
	inv := Inverse{account: account}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		cur, had := next.Verdicts[id]
		v := Verdict{Kind: cur.Kind, Attention: level, By: ByUser, Final: true, Verified: cur.Verified, At: now, Out: cur.Out, Arrived: cur.Arrived}
		inv.verdicts = append(inv.verdicts, priorVerdict{id, had, cur, v})
		next.Verdicts[id] = v
	}
	n, err := e.writeEvicting(a, next)
	if err != nil {
		return Inverse{}, err
	}
	inv.evicted = n
	return inv, nil
}

// Preview is exactly what a rule made for one message would bind: its From
// address (mail with no List-Id), or its list and From's domain when a
// signature by that domain covered From and List-Id ("" otherwise). It is
// comparable, for the caller to hold behind a token until the user
// confirms.
type Preview struct {
	Account  string
	Message  string
	From     string
	List     string
	Domain   string
	Verified bool
	// GitHub: From is at github.com or the List-Id is under it, read off
	// the headers decide reads. Its rule would bind a repository's list,
	// people and bots alike (docs/inbox.md, 4).
	GitHub bool
	// Bot: From is a GitHub bot (headers.Bot), held at today under a rule
	// at now.
	Bot bool
}

// Preview reads the message's files and verifies its sender. A message
// whose copies disagree, on headers or on signatures, binds nothing.
func (e *Engine) Preview(ctx context.Context, account, id string) (Preview, error) {
	a, err := e.acct(account)
	if err != nil {
		return Preview{}, err
	}
	if !validID(id) {
		return Preview{}, errors.New("attention: bad message-id")
	}
	msgs, err := a.mail.Headers(ctx, notmuch.IDsQuery([]string{id}))
	if err != nil {
		return Preview{}, err
	}
	var files []string
	for _, msg := range msgs {
		if msg.ID == id {
			files = msg.Filename
		}
	}
	m, err := readMessage(a.maildir, files)
	if err != nil {
		return Preview{}, err
	}
	defer m.close()
	if !m.agree || m.h.key() == "" {
		return Preview{}, ErrNoSender
	}
	s, err := m.verify(ctx, e.verifier)
	if err != nil {
		return Preview{}, err
	}
	if m.sigsDisagree {
		return Preview{}, ErrNoSender
	}
	p := Preview{Account: account, Message: id, Bot: m.h.Bot,
		GitHub: (m.h.From != "" && m.h.domain() == "github.com") || strings.HasSuffix(m.h.List, ".github.com")}
	if m.h.HasList {
		p.List, p.Verified = m.h.List, s.List
		if s.List {
			p.Domain = m.h.domain()
		}
	} else {
		p.From, p.Verified = m.h.From, s.From
	}
	return p, nil
}

// Recent mail: what the chooser shows of the mail claiming a message's
// sender (docs/inbox.md, 4). Apart from earlier, which is the model's.
const (
	RecentMax     = 5
	RecentWindow  = 30 * 24 * time.Hour
	RecentSubject = 200 // runes of a subject kept
)

// RecentMail is one message claiming the sender: its date and subject.
type RecentMail struct {
	Timestamp int64
	Subject   string
}

// Recent is the date and subject of up to RecentMax messages, the message
// itself among them, whose From is the message's From address (notmuch's
// From read and compared as earlier does), dated in the RecentWindow
// before now, newest first, any tags; nil when that From isn't one
// mailbox. The caller asks only once Preview found one sender. It reads
// the account's database alone, and says nothing of who sent any of it:
// From can be forged.
func (e *Engine) Recent(ctx context.Context, account, id string) ([]RecentMail, error) {
	a, err := e.acct(account)
	if err != nil {
		return nil, err
	}
	if !validID(id) {
		return nil, errors.New("attention: bad message-id")
	}
	msgs, err := a.mail.Headers(ctx, notmuch.IDsQuery([]string{id}))
	if err != nil {
		return nil, err
	}
	from := ""
	for _, m := range msgs {
		if m.ID == id {
			from = senderOf(m.Headers["From"])
		}
	}
	at := e.now().Unix()
	since := at - int64(RecentWindow/time.Second)
	q := fromQuery(from, since, at)
	if q == "" {
		return nil, nil
	}
	got, err := a.mail.Recent(ctx, q, earlierAsk)
	if err != nil {
		return nil, err
	}
	out := []RecentMail{}
	for _, m := range got {
		if len(out) == RecentMax {
			break
		}
		if m.Timestamp > at || m.Timestamp < since || senderOf(m.Headers["From"]) != from {
			continue
		}
		subj := m.Headers["Subject"]
		if r := []rune(subj); len(r) > RecentSubject {
			subj = string(r[:RecentSubject])
		}
		out = append(out, RecentMail{Timestamp: m.Timestamp, Subject: subj})
	}
	return out, nil
}

// CreateRule makes the rule p describes, at level, replacing the rule for
// the same sender if there is one. The rules' revision moves on, so the
// next pass re-decides the inbox mail it matches.
func (e *Engine) CreateRule(p Preview, level Level) (Inverse, error) {
	a, err := e.acct(p.Account)
	if err != nil {
		return Inverse{}, err
	}
	r := Rule{From: p.From, List: p.List, Domain: p.Domain, Attention: level, At: e.now()}
	if err := r.validate(); err != nil {
		return Inverse{}, fmt.Errorf("attention: rule: %w", err)
	}
	if r.Domain != "" && !p.Verified {
		return Inverse{}, errors.New("attention: rule: a signing domain on an unverified preview")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.storeErr {
		return Inverse{}, ErrStore
	}
	next := a.file.clone()
	prior := &priorRule{key: r.key(), installed: r}
	if i := slices.IndexFunc(next.Rules, func(o Rule) bool { return o.key() == r.key() }); i >= 0 {
		prior.had, prior.r = true, next.Rules[i]
		next.Rules[i] = r
	} else {
		next.Rules = append(next.Rules, r)
	}
	next.Revision++
	n, err := e.writeEvicting(a, next)
	if err != nil {
		return Inverse{}, err
	}
	poke(a)
	return Inverse{account: p.Account, rule: prior, evicted: n}, nil
}

func sameRule(r, s Rule) bool {
	return r.From == s.From && r.List == s.List && r.Domain == s.Domain && r.Attention == s.Attention && r.At.Equal(s.At)
}

// Apply undoes a correction where what it installed is still there, and
// says what it put back and what it left. A message it leaves with no
// verdict is judged again by the next pass; a rule it restores or removes
// moves the rules' revision on.
func (e *Engine) Apply(inv Inverse) (Undone, error) {
	a, err := e.acct(inv.account)
	if err != nil {
		return Undone{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.storeErr {
		return Undone{}, ErrStore
	}
	var u Undone
	next := a.file.clone()
	for _, p := range inv.verdicts {
		cur, has := next.Verdicts[p.id]
		if !has || cur.By != ByUser || cur.Attention != p.installed.Attention || !cur.At.Equal(p.installed.At) {
			u.Kept = append(u.Kept, p.id)
			continue
		}
		if p.had {
			p.v.Out = cur.Out
			next.Verdicts[p.id] = p.v
		} else {
			delete(next.Verdicts, p.id)
		}
		u.Restored = append(u.Restored, p.id)
	}
	if p := inv.rule; p != nil {
		i := slices.IndexFunc(next.Rules, func(o Rule) bool { return o.key() == p.key })
		switch {
		case i < 0 || !sameRule(next.Rules[i], p.installed):
			u.RuleKept = true
		case p.had:
			next.Rules[i] = p.r
			u.Rule = true
		default:
			next.Rules = slices.Delete(next.Rules, i, i+1)
			u.Rule = true
		}
		if u.Rule {
			next.Revision++
		}
	}
	if len(u.Restored) == 0 && !u.Rule {
		return u, nil
	}
	if err := e.writeLocked(a, next); err != nil {
		return Undone{}, err
	}
	poke(a)
	return u, nil
}
