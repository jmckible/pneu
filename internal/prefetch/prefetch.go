// Package prefetch fetches a message's images at arrival (docs/trackers.md,
// step 4d): one worker, one pass at a time, over each account's mail that
// changed since its last whole pass. It fetches nothing and runs no
// notmuch itself: mail comes through Mail (*web.Server), and the cache,
// the ledger and every fetch through Store (*imgstore.Store). It logs a
// fixed line with the account's name and counts, never a Message-ID, a
// URL, a host or an error's words.
package prefetch

import (
	"context"
	"errors"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmckible/pneu/internal/imgstore"
)

// Mail is what a pass reads mail through. Its body is the bytes /body
// sends and its state the function /body uses, so the pass and the page
// can't disagree.
type Mail interface {
	// AccountReady: the account's first pull has completed.
	AccountReady(account string) bool
	// MailRevision is the account database's "uuid lastmod".
	MailRevision(ctx context.Context, account string) (string, error)
	// MailSince lists the ids of every message whose lastmod is from or
	// later, spam and trash included; every message when from < 0.
	MailSince(ctx context.Context, account string, from int64) ([]string, error)
	// MailHeads reads the messages ids names without their bodies; an id
	// it doesn't answer for is gone.
	MailHeads(ctx context.Context, account string, ids []string) ([]Head, error)
	// MailFrame reads one message whole: ErrGone when there is none.
	MailFrame(ctx context.Context, account, id string) (Frame, error)
}

// Head is a message as its headers show it.
type Head struct {
	ID string
	// Newest is its files' newest time; TimeOK false when that can't be
	// read (imgstore.Newest).
	Newest time.Time
	TimeOK bool
	// Held: spam or trash.
	Held bool
}

// Frame is one read of a message, whole: one observation decides (D9).
// TimeOK is whether the newest time of this read's own file list could be
// read; State is worked out from that time and this read's tags. HTML
// false: no HTML body, and no Gen, Content or State.
type Frame struct {
	TimeOK       bool
	HTML         bool
	Gen, Content string
	State        imgstore.State
}

// ErrGone is MailFrame's answer for a message that is no longer there.
var ErrGone = errors.New("prefetch: no such message")

// Store is what a pass needs of *imgstore.Store.
type Store interface {
	Start(account string) (start int64, bad bool)
	SetStart(account string, t time.Time) error
	Seen(account, id string) bool
	MarkSeen(account string, ids []string) (fresh []string, err error)
	Cursor(account string) string
	SetCursor(account, cursor string) error
	Prefetch(ctx context.Context, account, gen, content string, urls []string) error
}

// headsAtOnce is how many ids one MailHeads call names.
const headsAtOnce = 100

// Prefetcher is the queue and the worker: one flag per account, one worker
// for all of them.
type Prefetcher struct {
	mail     Mail
	store    Store
	accounts []string
	now      func() time.Time

	mu     sync.Mutex
	queue  []string // the accounts kicked, in the order they were
	kicked map[string]bool
	wake   chan struct{}

	// passed runs after each pass with what it did; tests only.
	passed func(account string, r Report)
}

// Report is what one pass did, the counts its log line gives.
type Report struct {
	Ran        bool // the account had a readable start and was ready
	Listed     int  // ids the listing gave
	Claimed    int  // messages this pass claimed
	Prefetched int  // messages a Prefetch finished for
	Failed     int  // steps that failed twice, left claimed and pending
	Whole      bool // it got through its whole list: the cursor moved
}

// New makes the prefetcher for accounts. Nothing runs until Run.
func New(mail Mail, store Store, accounts []string) *Prefetcher {
	return &Prefetcher{
		mail: mail, store: store, accounts: accounts, now: time.Now,
		kicked: map[string]bool{}, wake: make(chan struct{}, 1),
	}
}

// Kick asks for a pass of account. It never blocks: a kick while one is
// asked for is that one, and a kick during the account's pass makes it
// run once more.
func (p *Prefetcher) Kick(account string) {
	p.mu.Lock()
	if !p.kicked[account] && p.known(account) {
		p.kicked[account] = true
		p.queue = append(p.queue, account)
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Prefetcher) known(account string) bool {
	for _, a := range p.accounts {
		if a == account {
			return true
		}
	}
	return false
}

// next takes the account kicked first, clearing its flag.
func (p *Prefetcher) next() (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.queue) == 0 {
		return "", false
	}
	a := p.queue[0]
	p.queue = p.queue[1:]
	delete(p.kicked, a)
	return a, true
}

// Run is the worker, until ctx (the server's) ends: nothing starts after
// it, and it returns once the step in hand has. Its caller joins it
// before the store closes. No pass runs while a ready account whose
// ledger can be read has no start: what was kicked stays queued, and the
// worker waits for the next kick to try the starts again.
func (p *Prefetcher) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if p.queued() {
			// A wake from before this look is answered by it: only a kick
			// after it tries the starts again.
			select {
			case <-p.wake:
			default:
			}
			ok := p.starts(ctx)
			if ctx.Err() != nil {
				return
			}
			if ok {
				if account, next := p.next(); next {
					p.run(ctx, account)
					continue
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		}
	}
}

// run is one account's pass, and its log line.
func (p *Prefetcher) run(ctx context.Context, account string) {
	r := p.pass(ctx, account)
	if r.Ran && (r.Claimed > 0 || r.Failed > 0 || !r.Whole) {
		log.Printf("prefetch %s: %d listed, %d claimed, %d prefetched, %d failed, whole %v",
			account, r.Listed, r.Claimed, r.Prefetched, r.Failed, r.Whole)
	}
	if p.passed != nil {
		p.passed(account, r)
	}
}

// queued: an account is kicked and waiting for its pass.
func (p *Prefetcher) queued() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queue) > 0
}

// starts writes the proxy's start for every account that is ready and has
// none, before any pass (D8): one account's long pass doesn't leave
// another without its start. A start that can't be read stays so. It says
// whether every ready account whose ledger can be read now has a start: a
// failed write is taken at what the ledger then says (D7), the line it may
// have left counting.
func (p *Prefetcher) starts(ctx context.Context) bool {
	all := true
	for _, a := range p.accounts {
		if ctx.Err() != nil {
			return false
		}
		if start, bad := p.store.Start(a); start != 0 || bad || !p.mail.AccountReady(a) {
			continue
		}
		if err := p.store.SetStart(a, p.now()); err != nil {
			log.Printf("prefetch %s: the proxy's start couldn't be written", a)
			if start, bad := p.store.Start(a); start == 0 && !bad {
				all = false
			}
		}
	}
	return all
}

// parseRevision reads "uuid lastmod".
func parseRevision(r string) (uuid string, lastmod int64, ok bool) {
	u, l, found := strings.Cut(r, " ")
	if !found || u == "" || strings.ContainsAny(u, " \t\r\n") {
		return "", 0, false
	}
	n, err := strconv.ParseInt(l, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != l {
		return "", 0, false
	}
	return u, n, true
}

// pass is one account's pass (docs/trackers.md, "Settled for 4d", A
// pass): a message is fetched for only the first time a pass sees it, and
// only if it is then pending.
func (p *Prefetcher) pass(ctx context.Context, account string) (r Report) {
	start, bad := p.store.Start(account)
	if bad || start == 0 || !p.mail.AccountReady(account) {
		return r
	}
	r.Ran = true
	rev, err := p.mail.MailRevision(ctx, account)
	if err != nil {
		return r
	}
	uuid, at, ok := parseRevision(rev)
	if !ok {
		return r
	}
	// The cursor, if it is this database's and not ahead of it; else a
	// sweep (D9).
	from := int64(-1)
	if cu, cl, ok := parseRevision(p.store.Cursor(account)); ok && cu == uuid && cl <= at {
		from = cl
	}
	ids, err := p.mail.MailSince(ctx, account, from)
	if err != nil {
		return r
	}
	r.Listed = len(ids)
	var fresh []string
	for _, id := range ids {
		if !p.store.Seen(account, id) {
			fresh = append(fresh, id)
		}
	}
	// Each message's checks, in order: its files' time readable and before
	// the start, skipped and unclaimed; a time that can't be read, or spam
	// or trash, claimed and no more; the rest to read whole.
	var held, work []string
	for i := 0; i < len(fresh); i += headsAtOnce {
		chunk := fresh[i:min(i+headsAtOnce, len(fresh))]
		heads, err := p.mail.MailHeads(ctx, account, chunk)
		if err != nil {
			return r
		}
		got := make(map[string]Head, len(heads))
		for _, h := range heads {
			got[h.ID] = h
		}
		for _, id := range chunk {
			h, ok := got[id]
			switch {
			case !ok:
			case h.TimeOK && imgstore.Before(h.Newest, start):
			case !h.TimeOK || h.Held:
				held = append(held, id)
			default:
				work = append(work, id)
			}
		}
	}
	if ctx.Err() != nil {
		return r
	}
	// Held messages are claimed for the whole list before any message is
	// fetched for, so a reader can take one out of spam ahead of the pass
	// only while it lists (D2).
	if len(held) > 0 {
		claimed, err := p.store.MarkSeen(account, held)
		if err != nil {
			return r
		}
		r.Claimed += len(claimed)
	}
	var again []string
	for _, id := range work {
		if ctx.Err() != nil || p.badStart(account) {
			return r
		}
		// The claim is on disk, synced, before anything is fetched for the
		// message (D1); one already there is someone else's (a write that
		// took it out of spam, D2), and it isn't fetched for.
		claimed, err := p.store.MarkSeen(account, []string{id})
		if err != nil {
			return r
		}
		if len(claimed) == 0 {
			continue
		}
		r.Claimed++
		switch done, err := p.step(ctx, account, id); {
		case errors.Is(err, errBadLedger):
			return r
		case err != nil:
			again = append(again, id)
		case done:
			r.Prefetched++
		}
	}
	// A step that failed is tried once more, then left: claimed, pending,
	// a click.
	for _, id := range again {
		if ctx.Err() != nil || p.badStart(account) {
			return r
		}
		switch done, err := p.step(ctx, account, id); {
		case errors.Is(err, errBadLedger):
			return r
		case err != nil:
			r.Failed++
		case done:
			r.Prefetched++
		}
	}
	// A ledger gone bad after the last step's look (its Prefetch's own
	// write) leaves the cursor too.
	if ctx.Err() != nil || p.badStart(account) {
		return r
	}
	if err := p.store.SetCursor(account, rev); err != nil {
		log.Printf("prefetch %s: the cursor couldn't be written", account)
	}
	r.Whole = true
	return r
}

// badStart: the account's ledger can't be read now (a ledger write
// failed, its own or a tag write's, and the file then couldn't be read).
// Every message is then pending, so nothing may be fetched for, and a
// pass that sees it ends with the cursor where it was.
func (p *Prefetcher) badStart(account string) bool {
	_, bad := p.store.Start(account)
	return bad
}

var (
	// errPanic is a step that panicked: a failed try.
	errPanic = errors.New("prefetch: a step panicked")
	// errBadLedger is a step that found the ledger unreadable once its
	// read returned: the pass ends, and it is no try.
	errBadLedger = errors.New("prefetch: the ledger can't be read")
)

// step reads a claimed message whole and, if it is pending, prefetches
// its body's images. done: a Prefetch finished. One read decides: a time
// now unreadable or before the start, a message now held, no HTML body, or
// a generation already in the ledger, and nothing more. The ledger is
// looked at once more between that read and Prefetch: a bad one reads as
// pending (State), and a message isn't fetched for on that answer.
func (p *Prefetcher) step(ctx context.Context, account, id string) (done bool, err error) {
	defer func() {
		if recover() != nil {
			done, err = false, errPanic
		}
	}()
	f, err := p.mail.MailFrame(ctx, account, id)
	if errors.Is(err, ErrGone) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !f.TimeOK || !f.HTML || f.State != imgstore.Pending {
		return false, nil
	}
	if p.badStart(account) {
		return false, errBadLedger
	}
	if err := p.store.Prefetch(ctx, account, f.Gen, f.Content, URLs(f.Content)); err != nil {
		return false, err
	}
	return true, nil
}
