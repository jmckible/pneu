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

// Used is what the message has spent: URLs started and bytes read.
func (m *MessageBudget) Used() (urls int, bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.urls, m.bytes
}

// window is one hour's spending, from its first request.
type window struct {
	start time.Time
	reqs  int
	bytes int64
}

func (w *window) roll(now time.Time) {
	if w.start.IsZero() || now.Sub(w.start) >= time.Hour || now.Before(w.start) {
		*w = window{start: now}
	}
}

// The spenders below lock f.mu, then the message's mu: never the other way.

// windows rolls and returns the account's window and the overall one.
func (f *Fetcher) windows(account string) (*window, *window) {
	now := f.now()
	a := f.accounts[account]
	if a == nil {
		a = &window{}
		f.accounts[account] = a
	}
	a.roll(now)
	f.all.roll(now)
	return a, &f.all
}

// startURL spends a URL of the message and a request of each hourly
// ceiling, or nothing and false if any is spent.
func (f *Fetcher) startURL(account string, m *MessageBudget) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	a, all := f.windows(account)
	if m.urls >= MaxURLs || m.bytes >= MaxMessageBytes ||
		a.reqs >= f.limits.AccountRequests || a.bytes >= f.limits.AccountBytes ||
		all.reqs >= f.limits.Requests || all.bytes >= f.limits.Bytes {
		return false
	}
	m.urls++
	a.reqs++
	all.reqs++
	return true
}

// startHop spends a request of each hourly ceiling for a redirect's hop.
func (f *Fetcher) startHop(account string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, all := f.windows(account)
	if a.reqs >= f.limits.AccountRequests || all.reqs >= f.limits.Requests {
		return false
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
	a, all := f.windows(account)
	return max(0, min(MaxMessageBytes-m.bytes, f.limits.AccountBytes-a.bytes, f.limits.Bytes-all.bytes))
}

// reserve spends up to want bytes of all three byte budgets and returns
// how many; refund gives back what a read didn't use. Reserving before
// the read keeps concurrent fetches from overshooting a budget together.
func (f *Fetcher) reserve(account string, m *MessageBudget, want int64) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	a, all := f.windows(account)
	n := max(0, min(want, MaxMessageBytes-m.bytes, f.limits.AccountBytes-a.bytes, f.limits.Bytes-all.bytes))
	m.bytes += n
	a.bytes += n
	all.bytes += n
	return n
}

func (f *Fetcher) refund(account string, m *MessageBudget, n int64) {
	if n <= 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	a, all := f.windows(account)
	m.bytes = max(0, m.bytes-n)
	a.bytes = max(0, a.bytes-n)
	all.bytes = max(0, all.bytes-n)
}

// charge spends n bytes whatever is left: bytes that came over the wire
// past a budget are still spent.
func (f *Fetcher) charge(account string, m *MessageBudget, n int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	a, all := f.windows(account)
	m.bytes += n
	a.bytes += n
	all.bytes += n
}
