package imgproxy

import (
	"sync"
	"time"
)

const (
	MaxImageBytes   = 8 << 20  // one image
	MaxURLs         = 60       // URLs a message may fetch
	MaxMessageBytes = 24 << 20 // bytes a message may fetch, over all its hops
)

// Limits are the hourly ceilings, per account and over all accounts. A
// zero field takes DefaultLimits' value.
type Limits struct {
	AccountRequests int
	AccountBytes    int64
	Requests        int
	Bytes           int64
}

func DefaultLimits() Limits {
	return Limits{AccountRequests: 2000, AccountBytes: 512 << 20, Requests: 4000, Bytes: 1 << 30}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.AccountRequests <= 0 {
		l.AccountRequests = d.AccountRequests
	}
	if l.AccountBytes <= 0 {
		l.AccountBytes = d.AccountBytes
	}
	if l.Requests <= 0 {
		l.Requests = d.Requests
	}
	if l.Bytes <= 0 {
		l.Bytes = d.Bytes
	}
	return l
}

// MessageBudget is what one message may still fetch: MaxURLs URLs and
// MaxMessageBytes bytes. Safe for concurrent fetches.
type MessageBudget struct {
	mu    sync.Mutex
	urls  int
	bytes int64
}

// NewMessageBudget starts from what the message has already used, so a
// caller can rebuild it across requests.
func NewMessageBudget(urls int, bytes int64) *MessageBudget {
	return &MessageBudget{urls: max(urls, 0), bytes: max(bytes, 0)}
}

// Used is what the message has spent: URLs started and bytes read. The
// bytes include those reserved by reads still in flight, so it is exact
// once the message's fetches have returned.
func (m *MessageBudget) Used() (urls int, bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.urls, m.bytes
}

// window is one hour's spending, from the first thing spent in it. A
// rollover makes a new one and never resets an old one in place, so a
// reservation can give back what it didn't use to the hour that lent it.
type window struct {
	start time.Time
	reqs  int
	bytes int64
}

// live reports whether w is the hour now is in; nil or over, it has
// spent nothing that counts now.
func (w *window) live(now time.Time) bool {
	return w != nil && !now.Before(w.start) && now.Sub(w.start) < time.Hour
}

// The spenders below lock f.mu, then the message's mu: never the other way.

// current is the account's window and the overall one as they stand at
// now, nil for one that is over or never started. It starts nothing.
func (f *Fetcher) current(account string, now time.Time) (a, all *window) {
	if a = f.accounts[account]; !a.live(now) {
		a = nil
	}
	if all = f.all; !all.live(now) {
		all = nil
	}
	return a, all
}

// open is current, starting a new window for one that is over: only for
// something about to be spent in it.
func (f *Fetcher) open(account string, now time.Time) (a, all *window) {
	if a = f.accounts[account]; !a.live(now) {
		a = &window{start: now}
		f.accounts[account] = a
	}
	if !f.all.live(now) {
		f.all = &window{start: now}
	}
	return a, f.all
}

func (w *window) spent() (int, int64) {
	if w == nil {
		return 0, 0
	}
	return w.reqs, w.bytes
}

// over reports whether the message (its URLs too, when url) or a ceiling
// of either window, requests or bytes, is spent.
func (f *Fetcher) over(m *MessageBudget, a, all *window, url bool) bool {
	ar, ab := a.spent()
	r, b := all.spent()
	return (url && m.urls >= MaxURLs) || m.bytes >= MaxMessageBytes ||
		ar >= f.limits.AccountRequests || ab >= f.limits.AccountBytes ||
		r >= f.limits.Requests || b >= f.limits.Bytes
}

// spent reports whether a hop would be refused now, spending nothing:
// the check before waiting for a slot, a fetch's first hop (url) or a
// redirect's.
func (f *Fetcher) spent(account string, m *MessageBudget, url bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	a, all := f.current(account, f.now())
	return f.over(m, a, all, url)
}

// admit is a hop's admission, once its slots are held and just before
// DNS: unless a budget is spent, a request of each hourly ceiling and,
// for a fetch's first hop (url), one of the message's URLs. A refusal
// spends nothing and starts no window.
func (f *Fetcher) admit(account string, m *MessageBudget, url bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	now := f.now()
	a, all := f.current(account, now)
	if f.over(m, a, all, url) {
		return false
	}
	a, all = f.open(account, now)
	if url {
		m.urls++
	}
	a.reqs++
	all.reqs++
	return true
}

// remaining is the fewest bytes any of the three byte budgets has left.
func (f *Fetcher) remaining(account string, m *MessageBudget) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	a, all := f.current(account, f.now())
	_, ab := a.spent()
	_, b := all.spent()
	return max(0, min(MaxMessageBytes-m.bytes, f.limits.AccountBytes-ab, f.limits.Bytes-b))
}

// reservation is bytes taken from all three byte budgets before a read,
// and the hourly windows they came from; last when it left one of the
// budgets at zero.
type reservation struct {
	n      int64
	a, all *window
	last   bool
}

// reserve takes up to want bytes of all three byte budgets; refund gives
// back what a read didn't use, to the windows that lent it, whatever hour
// it is now. A read's bytes belong to the hour that reserved them.
// Reserving before the read keeps concurrent fetches from overshooting a
// budget together.
func (f *Fetcher) reserve(account string, m *MessageBudget, want int64) reservation {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	now := f.now()
	a, all := f.current(account, now)
	_, ab := a.spent()
	_, b := all.spent()
	left := min(MaxMessageBytes-m.bytes, f.limits.AccountBytes-ab, f.limits.Bytes-b)
	n := min(want, left)
	if n <= 0 {
		return reservation{}
	}
	a, all = f.open(account, now)
	m.bytes += n
	a.bytes += n
	all.bytes += n
	return reservation{n: n, a: a, all: all, last: n == left}
}

func (f *Fetcher) refund(r reservation, m *MessageBudget, n int64) {
	if n <= 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bytes -= n
	r.a.bytes -= n
	r.all.bytes -= n
}
