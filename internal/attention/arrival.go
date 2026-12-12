package attention

import (
	"context"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/jmckible/pneu/internal/notmuch"
)

// Arrival (docs/attention.md "As built: arrival"). A message's file time
// is Gmail's internalDate (lieer sets it). A message arrived if its first
// verdict finds it unread, not quiet, with its oldest file after this
// engine started and within ArrivalWindow before now: everything Gmail had
// before the process started is silent. Only Verdict.Arrived is stored;
// the quiet ids are memory, which a restart may forget because it moves
// the cutoff past every message they named. Inventing an arrival is the
// failure to avoid; losing one is accepted.

// Bounds of an arrival.
const (
	// ArrivalWindow is how recent a message's oldest file must be, by this
	// machine's clock, for its first verdict to record an arrival.
	ArrivalWindow = 30 * time.Minute
	// QuietFor is how long an id stays quiet, and how long arrivals stop
	// when the quiet list is full.
	QuietFor = time.Hour
)

// maxQuiet bounds an account's quiet ids; a variable for tests.
var maxQuiet = 500

// quiet is an account's quiet ids, under a lock of its own so that a tag
// write never waits on the verdict store: ids that may lack a verdict
// inside their half hour without being new (pneu returned them to the
// inbox, or their verdict was dropped), each with when it was added, and
// until, while set, no arrival at all (the list was full).
type quiet struct {
	mu    sync.Mutex
	ids   map[string]time.Time
	until time.Time
}

// add makes ids quiet as of now; an id already there is renewed. Past
// maxQuiet nothing is dropped: until moves QuietFor on.
func (q *quiet) add(ids []string, now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(now)
	if q.ids == nil {
		q.ids = map[string]time.Time{}
	}
	for _, id := range ids {
		if _, ok := q.ids[id]; !ok && len(q.ids) >= maxQuiet {
			if u := now.Add(QuietFor); u.After(q.until) {
				q.until = u
			}
			continue
		}
		q.ids[id] = now
	}
}

func (q *quiet) pruneLocked(now time.Time) {
	for id, at := range q.ids {
		if !now.Before(at.Add(QuietFor)) {
			delete(q.ids, id)
		}
	}
	if !now.Before(q.until) {
		q.until = time.Time{}
	}
}

// holds reports whether, as of now, id may not arrive: it is quiet, or
// the list is full.
func (q *quiet) holds(id string, now time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(now)
	_, ok := q.ids[id]
	return ok || now.Before(q.until)
}

// Quiet makes ids quiet before a write of pneu's own returns them to the
// inbox (an undone archive): mail the user has handled is not new however
// recent its file. Memory only, under the quiet list's own lock: it never
// waits on the verdict store and never fails.
func (e *Engine) Quiet(account string, ids []string) {
	if a, ok := e.accts[account]; ok {
		a.quiet.add(slices.Clone(ids), e.now())
	}
}

// oldest is the oldest of a message's files' modification times; false
// when a file doesn't stat or the message has more files than were
// opened (n, notmuch's count).
func (m *message) oldest(n int) (time.Time, bool) {
	if n == 0 || len(m.copies) != n {
		return time.Time{}, false
	}
	var oldest time.Time
	for _, c := range m.copies {
		fi, err := c.f.Stat()
		if err != nil {
			return time.Time{}, false
		}
		if t := fi.ModTime(); oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
	}
	return oldest, true
}

// arrival is when a message whose first verdict is being made arrived: its
// oldest file's time, if that is after cutoff, not after now, and within
// ArrivalWindow before now; zero otherwise.
func (m *message) arrival(n int, cutoff, now time.Time) time.Time {
	t, ok := m.oldest(n)
	if !ok || !t.After(cutoff) || t.After(now) || now.Sub(t) > ArrivalWindow || !validTime(t) {
		return time.Time{}
	}
	return t.UTC().Truncate(time.Second)
}

// stillArrived reports whether an arrival recorded at arrived stands for
// a message whose files have changed since: its oldest file is still
// after the cutoff and no more than ArrivalWindow older than arrived. The
// cutoff is this engine's start, never earlier than the one the mark was
// made under, so a mark is only ever removed.
func (e *Engine) stillArrived(m *message, n int, arrived time.Time) bool {
	t, ok := m.oldest(n)
	return ok && t.After(e.start) && arrived.Sub(t) <= ArrivalWindow
}

// recheck asks notmuch again, just before the commit, about every
// first-sight decision that records an arrival: one no longer in the
// inbox, no longer unread, or whose files differ from those decided on
// commits without the mark. A lookup that fails drops every mark.
func (e *Engine) recheck(ctx context.Context, a *acct, ds []decided) {
	var ids []string
	for _, d := range ds {
		if d.expect == nil && !d.v.Arrived.IsZero() {
			ids = append(ids, d.id)
		}
	}
	if len(ids) == 0 {
		return
	}
	ok := map[string]string{}
	msgs, err := a.mail.Headers(ctx, notmuch.IDsQuery(ids))
	if err != nil {
		log.Printf("attention %s: rereading arrivals: %v", a.name, err)
	}
	for _, m := range msgs {
		if m.Match && slices.Contains(m.Tags, "inbox") && slices.Contains(m.Tags, "unread") {
			ok[m.ID] = fileKey(m.Filename)
		}
	}
	for i := range ds {
		if d := &ds[i]; d.expect == nil && !d.v.Arrived.IsZero() && ok[d.id] != d.v.Files {
			d.v.Arrived = time.Time{}
		}
	}
}
