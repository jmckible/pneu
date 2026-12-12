package web

import (
	"log"
	"net/http"
	"sync"
	"time"
)

// PhoneSyncGap spaces the syncs a phone asks for, per account, across
// /sync and a first pull's Retry: the engine's one-entry queue coalesces a
// burst but not a steady stream, and a phone that asks during every run
// (a page reloading, or one that misbehaves) would run gmi back to back,
// past a failing account's backoff, against the Gmail quota and the
// desk's own writes. The desk's launch and the engine's schedule are not
// spaced here.
const PhoneSyncGap = time.Minute

// phoneSpacing is when each account last took a phone's sync request.
type phoneSpacing struct {
	mu  sync.Mutex
	at  map[string]time.Time
	gap time.Duration    // PhoneSyncGap; tests shorten it
	now func() time.Time // time.Now; tests replace it
}

// take reports whether account may take a phone's request now, and if so
// counts it as taken; if not, how long until it may.
func (p *phoneSpacing) take(account string) (bool, time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now
	if p.now != nil {
		now = p.now
	}
	gap := PhoneSyncGap
	if p.gap != 0 {
		gap = p.gap
	}
	t := now()
	if last, ok := p.at[account]; ok && t.Sub(last) < gap && !t.Before(last) {
		return false, gap - t.Sub(last)
	}
	if p.at == nil {
		p.at = map[string]time.Time{}
	}
	p.at[account] = t
	return true, 0
}

// waitSeconds is d in whole seconds, rounded up, at least one: when a
// phone may ask again.
func waitSeconds(d time.Duration) int {
	return max(1, int((d+time.Second-1)/time.Second))
}

// syncNow handles POST /sync (S in the app): queue an immediate sync on every
// account. The engine coalesces a request made while one is pending or
// running, so repeated presses cost one extra run at most. Host, Origin and
// the session are the middleware's, as for every POST. The answer only says
// the request was queued; the SSE `sync` event reports a pull that changed
// something.
func (s *Server) syncNow(w http.ResponseWriter, r *http.Request) {
	if s.Syncer == nil {
		tagFail(w, http.StatusServiceUnavailable, "sync unavailable")
		return
	}
	if _, phone := phoneOf(r); phone {
		s.syncPhoneNow(w)
		return
	}
	queued := s.syncAll()
	if queued == 0 && len(s.Accounts) > 0 {
		tagFail(w, http.StatusServiceUnavailable, "sync unavailable")
		return
	}
	tagJSON(w, http.StatusOK, struct {
		OK       bool `json:"ok"`
		Accounts int  `json:"accounts"`
	}{true, queued})
}

// Launch is the control socket's `launch`, sent by `pneu open`: opening or
// focusing the window is when you want the mail your phone just announced.
// Every account is queued before it returns, so a page rendered after it
// already says Checking….
func (s *Server) Launch() {
	if s.Syncer != nil {
		s.syncAll()
	}
}

// syncAll queues an immediate sync on every account, tells open pages
// (SSE `account`, queued), and says how many took the request.
func (s *Server) syncAll() int {
	queued := 0
	for _, a := range s.Accounts {
		if err := s.Syncer.SyncNow(a.Name); err != nil {
			log.Printf("sync now %s: %v", a.Name, err)
			continue
		}
		queued++
		s.AccountChanged(a.Name)
	}
	return queued
}

// phoneSyncAnswer is /sync's answer to a phone: the accounts it queued,
// and when it queued none because each took one within PhoneSyncGap, in
// how many seconds one may (Wait). The page counts a sync only when one
// was queued, and asks again then.
type phoneSyncAnswer struct {
	OK       bool     `json:"ok"`
	Accounts int      `json:"accounts"`
	Queued   []string `json:"queued"`
	Wait     int      `json:"wait,omitempty"`
}

// syncPhoneNow is /sync for a phone: syncAll, but an account that took a
// phone's request within PhoneSyncGap is neither queued nor announced.
func (s *Server) syncPhoneNow(w http.ResponseWriter) {
	queued := []string{}
	var wait time.Duration
	for _, a := range s.Accounts {
		ok, left := s.phoneSyncs.take(a.Name)
		if !ok {
			if wait == 0 || left < wait {
				wait = left
			}
			continue
		}
		if err := s.Syncer.SyncNow(a.Name); err != nil {
			log.Printf("sync now %s: %v", a.Name, err)
			continue
		}
		queued = append(queued, a.Name)
		s.AccountChanged(a.Name)
	}
	ans := phoneSyncAnswer{OK: true, Accounts: len(queued), Queued: queued}
	if len(queued) == 0 {
		if wait == 0 && len(s.Accounts) > 0 {
			tagFail(w, http.StatusServiceUnavailable, "sync unavailable")
			return
		}
		if wait > 0 {
			ans.Wait = waitSeconds(wait)
		}
	}
	tagJSON(w, http.StatusOK, ans)
}
