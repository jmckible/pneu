package web

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/notmuch"
)

// The status file is the bar widget's whole view of pneu (shell/BarWidget.qml).
// It carries counts, first names, and sync health, never the token, the
// nonce, or anything from a message body.
const (
	// StatusDebounce collapses a burst of tag writes (a run of `a` presses)
	// into one rewrite.
	StatusDebounce = 500 * time.Millisecond
	// StatusHeartbeat rewrites the file with nothing else happening, so
	// `updated` going stale means the server is gone or wedged, whatever
	// sync is doing (an unpulled account never ends a sync). The widget
	// calls it stale at 20 minutes.
	StatusHeartbeat = 5 * time.Minute
)

// statusReadTimeout bounds each account's reads behind one rewrite.
const statusReadTimeout = 10 * time.Second

// laterGrace is how long a rewrite waits for Later's count once it has
// everything else: the unread counts are never held for it longer.
const laterGrace = time.Second

// unreadQuery is what the bar counts: unread threads still in the inbox.
const unreadQuery = "tag:unread and tag:inbox"

// statusSenders is how many sender names the tooltip gets.
const statusSenders = 5

// StatusPath is $XDG_STATE_HOME/pneu/status.json, default
// ~/.local/state/pneu/status.json.
func StatusPath() (string, error) {
	dir, err := stateDir()
	return filepath.Join(dir, "status.json"), err
}

// StatusDoc is status.json, version 1: the server's, and SSE `status`.
// A client daemon writes version 2 from it (internal/client).
type StatusDoc struct {
	Version  int             `json:"version"`
	Updated  string          `json:"updated"`
	Running  bool            `json:"running"`
	Unread   int             `json:"unread"`
	Senders  []string        `json:"senders"`
	Accounts []StatusAccount `json:"accounts"`
	// Attention counts the unread threads by attention, present only while
	// some account's inbox is sorted by it (attnActive) and every sorted
	// account's tally was read whole; an account that isn't sorted counts
	// all its unread as today, so the four add up to Unread. NowSenders are
	// then the first names of the newest threads at now, at most
	// statusSenders, as Senders are of all unread; absent when there are
	// none.
	Attention  *AttentionCounts `json:"attention,omitempty"`
	NowSenders []string         `json:"nowSenders,omitempty"`
	// LaterThreads is every thread in Later, read or not, across the
	// sorted accounts: the Later station's count (docs/inbox.md, 6),
	// present whenever some account is sorted and every sorted account's
	// inbox snapshot was read in time (laterGrace); LaterMore, only beside
	// it and only true, says a sorted inbox was past snapBound.
	// Independent of Attention: neither holds the other back. LaterUnread,
	// only beside it and only true, says one of those threads is unread:
	// the phone's accent on Later. The bar ignores all three.
	LaterThreads *int `json:"laterThreads,omitempty"`
	LaterMore    bool `json:"laterMore,omitempty"`
	LaterUnread  bool `json:"laterUnread,omitempty"`
}

// StatusAccount is one account in StatusDoc.
type StatusAccount struct {
	Name     string  `json:"name"`
	Unread   int     `json:"unread"`
	Pulled   bool    `json:"pulled"`
	LastSync *string `json:"lastSync"` // null until the first successful sync
	Failures int     `json:"failures"` // consecutive
	Error    *string `json:"error"`    // null after any success
	// State is the account's onboarding state (gmi.State); Progress its
	// first pull's, while State is "pulling".
	State    gmi.State     `json:"state"`
	Progress *ProgressView `json:"progress"`
	// Push is the account's push sync health; absent when off. Never
	// part of Sick.
	Push *PushView `json:"push,omitempty"`
	// Contacts is the account's contacts health (docs/contacts.md C9),
	// a closed enum; absent when off. Never part of Sick, and the bar
	// widget doesn't read it.
	Contacts string `json:"contacts,omitempty"`
	// Attention is the account's unread by attention, only while its inbox
	// is sorted by it and the document has Attention; the four add up to
	// Unread.
	Attention *AttentionCounts `json:"attention,omitempty"`
}

// Sick is the bar widget's "failing" for an account (shell/status.js
// accountSick): it needs re-auth or setting up, or its last sync failed.
func Sick(a StatusAccount) bool {
	switch a.State {
	case gmi.StateReauth, gmi.StateUnconfigured, gmi.StateUnauthorized:
		return true
	}
	return a.Failures > 0 || (a.Error != nil && *a.Error != "")
}

// FailingAccounts names the Sick accounts, in order.
func FailingAccounts(accts []StatusAccount) []string {
	var out []string
	for _, a := range accts {
		if Sick(a) {
			out = append(out, a.Name)
		}
	}
	return out
}

// ReauthCount counts the accounts whose Gmail access expired or was
// revoked: a consent fixes them.
func ReauthCount(accts []StatusAccount) int {
	n := 0
	for _, a := range accts {
		if a.State == gmi.StateReauth {
			n++
		}
	}
	return n
}

// Reauthing is ReauthCount over the last status doc written.
func (s *Server) Reauthing() int {
	s.pubStatus.mu.Lock()
	defer s.pubStatus.mu.Unlock()
	if s.pubStatus.last == nil {
		return 0
	}
	return ReauthCount(s.pubStatus.last.Accounts)
}

// Failing names the accounts failing in the last status doc written: the
// server's half of an agent callout (control.Situation).
func (s *Server) Failing() []string {
	s.pubStatus.mu.Lock()
	defer s.pubStatus.mu.Unlock()
	if s.pubStatus.last == nil {
		return nil
	}
	return FailingAccounts(s.pubStatus.last.Accounts)
}

// StatusChanged asks for a rewrite now: a sync or push ended.
func (s *Server) StatusChanged() { signal(s.statusNow) }

// statusSoon asks for a debounced rewrite: tags changed.
func (s *Server) statusSoon() { signal(s.statusTags) }

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// RunStatus writes the status file at path now, again on every
// StatusChanged, StatusDebounce after the last tag write, and every
// StatusHeartbeat; when ctx ends it writes it once more with running false
// and returns. Every write happens here, so they never interleave.
func (s *Server) RunStatus(ctx context.Context, path string) {
	s.writeStatus(path, true)
	debounce := time.NewTimer(StatusDebounce)
	debounce.Stop()
	heartbeat := time.NewTicker(StatusHeartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			debounce.Stop()
			s.writeStatus(path, false)
			return
		case <-s.statusTags:
			debounce.Reset(StatusDebounce)
			continue
		case <-s.statusNow:
		case <-debounce.C:
		case <-heartbeat.C:
		}
		debounce.Stop() // this write covers a pending tag rewrite too
		s.writeStatus(path, true)
	}
}

// writeStatus writes the file and broadcasts the same doc as SSE `status`
// (a client daemon's bar reads it from there), built once. The broadcast
// and the doc hello carries change together under status.mu.
func (s *Server) writeStatus(path string, running bool) {
	doc := s.statusSnapshot(running)
	if err := WriteStatusFile(path, doc); err != nil {
		log.Printf("status file: %v", err)
	}
	s.pubStatus.mu.Lock()
	s.pubStatus.last = &doc
	s.Hub.Broadcast("status", doc)
	s.pubStatus.mu.Unlock()
}

// statusPub is the last status doc broadcast. mu spans each broadcast
// and each /events subscription with its hello (Server.subscribe).
type statusPub struct {
	mu   sync.Mutex
	last *StatusDoc
}

// WriteStatusFile writes a status doc (either version) to path as the bar
// reads it: 0600, temp file and rename, so it never sees half a file.
func WriteStatusFile(path string, doc any) error {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // read by QML, never by a browser
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return writePrivate(path, b.String())
}

// statusSnapshot reads every account's database (readers never wait on
// lieer's writer) and the engine's sync health. An account whose database
// can't be read counts nothing rather than failing the whole file.
func (s *Server) statusSnapshot(running bool) StatusDoc {
	doc := StatusDoc{
		Version:  1,
		Updated:  s.now().Format(time.RFC3339),
		Running:  running,
		Senders:  []string{},
		Accounts: []StatusAccount{},
	}
	var threads, now []notmuch.ThreadSummary
	// attn is the document's attention, nil once any sorted account's
	// tally is missing: the bar then reads unread alone.
	var attn *AttentionCounts
	// tallies is each sorted account's Later count, read beside the rest.
	var tallies []*laterTally
	for _, a := range s.Accounts {
		if s.attnActive(a.Name) {
			tallies = append(tallies, s.tallyLater(a))
		}
	}
	if len(tallies) > 0 {
		attn = &AttentionCounts{}
	}
	for _, a := range s.Accounts {
		sa := StatusAccount{Name: a.Name}
		// A sorted account's unread is its tally's, so the four always add
		// up to it; a tally that isn't one moment's isn't published. It
		// waits on a deadline of its own, before the reads below start
		// theirs: a late tally leaves them their time.
		counted := false
		if s.attnActive(a.Name) {
			tctx, tcancel := context.WithTimeout(context.Background(), s.statusReadTimeout)
			v, stable, err := s.scan(tctx, a, scanUnread)
			tcancel()
			switch {
			case err != nil:
				log.Printf("status file: %v", err)
			case stable:
				t := v.(*unreadTally)
				c := t.counts
				sa.Unread, sa.Attention, counted = c.Now+c.Today+c.Later+c.Never, &c, true
				now = append(now, t.now...)
			}
			if !counted {
				attn = nil
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), s.statusReadTimeout)
		if !counted {
			if n, err := a.Count(ctx, unreadQuery, true); err != nil {
				log.Printf("status file: %v", err)
			} else {
				sa.Unread = n
			}
		}
		if ts, err := a.Search(ctx, unreadQuery, notmuch.SearchOpts{Limit: statusSenders}); err != nil {
			log.Printf("status file: %v", err)
		} else {
			threads = append(threads, ts...)
		}
		if attn != nil {
			if sa.Attention != nil {
				attn.sum(*sa.Attention)
			} else {
				attn.Today += sa.Unread
			}
		}
		cancel()
		if s.Syncer != nil {
			if st, err := s.Syncer.Status(a.Name); err == nil {
				v := viewOf(a.Name, st)
				sa.Pulled, sa.State, sa.Progress = st.Pulled, st.State, v.Progress
				sa.Failures = st.Failures
				if !st.LastSync.IsZero() {
					at := st.LastSync.Format(time.RFC3339)
					sa.LastSync = &at
				}
				if st.LastErr != nil {
					msg := st.LastErr.Error()
					sa.Error = &msg
				}
			}
		}
		sa.Push, sa.Contacts = s.pushView(a.Name), s.contactsView(a.Name)
		doc.Unread += sa.Unread
		doc.Accounts = append(doc.Accounts, sa)
	}
	if attn != nil {
		doc.Attention = attn
		if names := nowSenders(now); len(names) > 0 {
			doc.NowSenders = names
		}
	} else {
		for i := range doc.Accounts {
			doc.Accounts[i].Attention = nil
		}
	}
	if len(tallies) > 0 {
		grace, cancel := context.WithTimeout(context.Background(), laterGrace)
		later, more, unread, ok := 0, false, false, true
		for _, t := range tallies {
			if !t.wait(grace.Done()) {
				ok = false // the rest are waited for still, so each that misses is marked
				continue
			}
			later, more, unread = later+t.n, more || t.more, unread || t.unread
		}
		cancel()
		if ok {
			doc.LaterThreads, doc.LaterMore, doc.LaterUnread = &later, more, unread
		}
	}
	slices.SortStableFunc(threads, func(a, b notmuch.ThreadSummary) int { return cmp.Compare(b.Timestamp, a.Timestamp) })
	for _, t := range threads {
		name := firstName(t.Authors)
		if name != "" && !slices.Contains(doc.Senders, name) {
			doc.Senders = append(doc.Senders, name)
		}
		if len(doc.Senders) == statusSenders {
			break
		}
	}
	return doc
}

// laterTally is one sorted account's Later count on its way: its threads
// at later, whether one is unread and whether its inbox was past
// snapBound, the inbox snapshot's own (inboxSnap.later), so it costs a scan only when the lists' next read
// would. ok only for one moment's snapshot. done closes once the scan has
// answered, or its statusReadTimeout has passed.
type laterTally struct {
	done     chan struct{}
	n        int
	more, ok bool
	unread   bool
	// missed: the rewrite stopped waiting. A count that lands after asks
	// for another, so it comes back without waiting for the heartbeat.
	missed atomic.Bool
}

func (s *Server) tallyLater(a notmuch.Account) *laterTally {
	t := &laterTally{done: make(chan struct{})}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), s.statusReadTimeout)
		defer cancel()
		v, stable, err := s.scan(ctx, a, scanInbox)
		switch {
		case err != nil:
			log.Printf("status file: %v", err)
		case stable:
			in := v.(*inboxSnap)
			t.n, t.more, t.unread, t.ok = in.later, in.over, in.laterUnread, true
		}
		close(t.done)
		if t.ok && t.missed.Load() {
			s.statusSoon()
		}
	}()
	return t
}

// wait is the tally's ok, waiting for it until grace closes; one that
// hasn't landed by then is marked missed.
func (t *laterTally) wait(grace <-chan struct{}) bool {
	select {
	case <-t.done:
		return t.ok
	case <-grace:
	}
	t.missed.Store(true)
	select {
	case <-t.done:
		return t.ok
	default:
		return false
	}
}

// firstName is the bar's name for a thread: the first matched author's
// first word, or an address's local part. notmuch lists authors
// "Matched One, Matched Two| Unmatched".
func firstName(authors string) string {
	name, _, _ := strings.Cut(authors, "|")
	name, _, _ = strings.Cut(name, ",")
	name = strings.Trim(strings.TrimSpace(name), `"`)
	name, _, _ = strings.Cut(name, "@")
	if f := strings.Fields(name); len(f) > 0 {
		return f[0]
	}
	return ""
}
