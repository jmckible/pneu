package web

// Senders' photos on the phone (docs/contacts.md C5–C7): GET /avatar
// serves a photo the named account's contacts index names, and the
// phone's thread card shows one only for a message whose sender verified
// as attention's does (attention.VerifiedSender). Verifying is the
// passes' (RunSenders): at arrival, kicked after a sync as the image
// prefetch is, and a backfill at start and whenever a contacts index
// changes. A render only reads their verdicts.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmckible/pneu/internal/attention"
	"github.com/jmckible/pneu/internal/contacts"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/unsub"
)

const (
	// avatarCheckTime bounds one check, DNS and the body read included.
	avatarCheckTime = 20 * time.Second
	// avatarChecks run at once, every account's together: the passes are
	// one worker, and it starts no more than these.
	avatarChecks = 4
	// avatarBackfill is how many messages an account's backfill looks at,
	// newest first; avatarBackfillDays how far back it looks besides the
	// inbox.
	avatarBackfill     = 2000
	avatarBackfillDays = 30
	// avatarArrival: an arrival pass takes a message only if its oldest
	// file (Gmail's internalDate, as lieer sets it) is at most this old,
	// so a tag write on older mail (a read, an archive) never makes it
	// one: what moved it is the reader, and its check would say when.
	avatarArrival = 24 * time.Hour
	// avatarArrivalDated narrows the arrival pass's listing by the Date
	// header before any header is read: wider than avatarArrival for a
	// sender's skewed clock and a late delivery, and only a pre-filter,
	// avatarArrival being the rule.
	avatarArrivalDated = 3 * avatarArrival
	// avatarRetries is how many arrival passes try a failed check again;
	// a backfill tries every message with no verdict anyway.
	avatarRetries = 3
	// avatarSeen bounds each account's seen set (senderPasses.seen).
	avatarSeen = 50000
)

// avatar handles GET /avatar/{account}/{hash}: the photo, if the
// account's current index names it. Every other answer to an image load
// is the same 404, so a page learns nothing of the cache by asking.
func (s *Server) avatar(w http.ResponseWriter, r *http.Request) {
	if !ImageDest(r) {
		http.Error(w, "an image route answers only an image", http.StatusForbidden)
		return
	}
	acct, ok := s.account(r)
	hash := r.PathValue("hash")
	if !ok || !contacts.ValidHash(hash) || r.URL.EscapedPath() != avatarPath(acct.Name, hash) {
		http.NotFound(w, r)
		return
	}
	f, err := s.Contacts.OpenPhoto(acct.Name, hash)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if typ, err := rasterOf(f); err != nil || typ != "image/jpeg" {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	usePolicy(w, PolicyPart)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		io.CopyN(w, f, fi.Size())
	}
}

func avatarPath(account, hash string) string {
	return "/avatar/" + url.PathEscape(account) + "/" + hash
}

// photoOf is the /avatar path of addr's photo: from account's own index
// first, then each other account's in config order; "" when none has one.
func (s *Server) photoOf(account, addr string) string {
	if p, ok := s.Contacts.Lookup(account, addr); ok && p.Photo != "" {
		return avatarPath(account, p.Photo)
	}
	for _, a := range s.Accounts {
		if a.Name == account {
			continue
		}
		if p, ok := s.Contacts.Lookup(a.Name, addr); ok && p.Photo != "" {
			return avatarPath(a.Name, p.Photo)
		}
	}
	return ""
}

// own reports whether addr is one of the configured accounts' addresses:
// the user's own mail keeps its monogram (C6).
func (s *Server) own(addr string) bool {
	for _, a := range s.Accounts {
		if a.Email != "" && strings.EqualFold(a.Email, addr) {
			return true
		}
	}
	return false
}

// avatars gives each card on the phone whose sender has a photo and a
// verdict that it verifies its Avatar. msgs[i] is views[i]'s message. It
// only reads verdicts: no verdict yet is initials, and a render never
// waits on a check nor starts one (docs/contacts.md C7: a check is a DNS
// lookup the sender may see, so it happens when mail arrives).
func (s *Server) avatars(acct notmuch.Account, msgs []*notmuch.Message, views []messageView) {
	if s.Contacts == nil {
		return
	}
	for i := range views {
		v := &views[i]
		if v.FromMe || v.FromAddr == "" || s.own(v.FromAddr) {
			continue
		}
		src := s.photoOf(acct.Name, v.FromAddr)
		if src == "" {
			continue
		}
		m := msgs[i]
		if verified, known := s.senders.get(senderKey(acct.Name, m.ID, m.Filename, v.FromAddr)); known && verified {
			v.Avatar = src
		}
	}
}

// senderKey names a verdict: the account, the message and the files it
// was read from (another copy arriving is another check), and the
// address the card shows, hashed so the memo holds no address.
func senderKey(account, id string, files []string, addr string) string {
	sum := sha256.Sum256([]byte(account + "\x00" + id + "\x00" + attention.FileKey(files) + "\x00" + strings.ToLower(addr)))
	return hex.EncodeToString(sum[:])
}

// senderMemo is C7's memo: verdicts by senderKey, in memory, at most max
// of them (enough for every account's backfill twice over), the oldest
// going first. An error is never a verdict.
type senderMemo struct {
	mu       sync.Mutex
	max      int
	verdicts map[string]bool
	order    []string // verdicts' keys, oldest first
	// onGet runs on every read; tests only.
	onGet func()
}

// get is key's verdict, if there is one.
func (m *senderMemo) get(key string) (verified, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.onGet != nil {
		m.onGet()
	}
	v, ok := m.verdicts[key]
	return v, ok
}

func (m *senderMemo) put(key string, v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.verdicts == nil {
		m.verdicts = map[string]bool{}
	}
	if _, ok := m.verdicts[key]; !ok {
		m.order = append(m.order, key)
	}
	m.verdicts[key] = v
	for len(m.order) > max(m.max, 1) {
		delete(m.verdicts, m.order[0])
		m.order = m.order[1:]
	}
}

// --- the passes -------------------------------------------------------------

// senderJob is one pass asked for: an account's arrivals, or its
// backfill.
type senderJob struct {
	account  string
	backfill bool
}

// senderPasses is the passes' queue and the place each account's arrival
// pass has reached, for the one worker (RunSenders).
type senderPasses struct {
	mu     sync.Mutex
	queue  []senderJob
	queued map[senderJob]bool
	wake   chan struct{}
	// place is each account's arrival pass's "uuid lastmod".
	place map[string]string
	// retry is each account's messages whose check failed, and the
	// arrival passes left to try them.
	retry map[string]map[string]int
	// seen is each account's messages a pass has listed. The arrival pass
	// takes a message only the first time any pass lists it: a later
	// change to it (a read, a star, an archive, a label pulled) is the
	// reader's, and a check it caused would tell the sender when. Once
	// seen, only the retries and the backfill check it. In memory, so a
	// restart forgets it; the backfill at start covers that.
	seen map[string]*seenSet
	// seenMax is each account's seen set's bound, avatarSeen when 0;
	// tests set it.
	seenMax int
	// passed runs after each job; tests only.
	passed func(senderJob)
}

// seenSet is message ids, hashed so its size is its bound whatever an
// id's length, at most max of them, the oldest going first.
type seenSet struct {
	max  int
	ids  map[[32]byte]struct{}
	ring [][32]byte // ids's keys, oldest at next once full
	next int
}

func (s *seenSet) has(id string) bool {
	_, ok := s.ids[sha256.Sum256([]byte(id))]
	return ok
}

func (s *seenSet) add(id string) {
	k := sha256.Sum256([]byte(id))
	if _, ok := s.ids[k]; ok {
		return
	}
	if len(s.ring) < s.max {
		s.ring = append(s.ring, k)
	} else {
		delete(s.ids, s.ring[s.next])
		s.ring[s.next] = k
		s.next = (s.next + 1) % s.max
	}
	s.ids[k] = struct{}{}
}

// seenLocked is account's seen set, under p.mu.
func (p *senderPasses) seenLocked(account string) *seenSet {
	if p.seen == nil {
		p.seen = map[string]*seenSet{}
	}
	set := p.seen[account]
	if set == nil {
		set = &seenSet{max: cmp.Or(p.seenMax, avatarSeen), ids: map[[32]byte]struct{}{}}
		p.seen[account] = set
	}
	return set
}

// markSeen adds ids, listed newest first, to account's seen set, oldest
// first so the newest are kept longest.
func (p *senderPasses) markSeen(account string, ids []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	set := p.seenLocked(account)
	for _, id := range slices.Backward(ids) {
		set.add(id)
	}
}

// ArriveSenders asks for an arrival pass of account: gmi's OnSynced, as
// the image prefetch is kicked. It never blocks; a job already waiting
// is that one.
func (s *Server) ArriveSenders(account string) {
	if _, ok := s.byName[account]; ok {
		s.passes.ask(senderJob{account: account})
	}
}

// ContactsIndexed asks for a backfill of every account: account's
// contacts index changed, and a photo in any account's index is a photo
// for every account's mail (photoOf). It is the contacts book's OnIndex,
// and never blocks.
func (s *Server) ContactsIndexed(string) {
	for _, a := range s.Accounts {
		s.passes.ask(senderJob{account: a.Name, backfill: true})
	}
}

func (p *senderPasses) ask(j senderJob) {
	p.mu.Lock()
	if p.queued == nil {
		p.queued = map[senderJob]bool{}
	}
	if !p.queued[j] {
		p.queued[j] = true
		p.queue = append(p.queue, j)
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *senderPasses) next() (senderJob, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.queue) == 0 {
		return senderJob{}, false
	}
	j := p.queue[0]
	p.queue = p.queue[1:]
	delete(p.queued, j)
	return j, true
}

// RunSenders is the passes' worker, until ctx ends; it starts with a
// backfill of every account. Its caller joins it at shutdown.
func (s *Server) RunSenders(ctx context.Context) {
	s.ContactsIndexed("")
	for ctx.Err() == nil {
		if j, ok := s.passes.next(); ok {
			s.senderJob(ctx, j)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.passes.wake:
		}
	}
}

// senderJob runs one job, and its log line: the account's name and
// counts, only when a check failed or the listing did. Never an address,
// a Message-ID or an error's words.
func (s *Server) senderJob(ctx context.Context, j senderJob) {
	defer func() {
		if recover() != nil {
			log.Printf("senders %s: a pass panicked", j.account)
		}
		if s.passes.passed != nil {
			s.passes.passed(j)
		}
	}()
	acct, ok := s.byName[j.account]
	if !ok || s.Contacts == nil {
		return
	}
	var checked, failed int
	var err error
	if j.backfill {
		checked, failed, err = s.backfillSenders(ctx, acct)
	} else {
		checked, failed, err = s.arriveSenders(ctx, acct)
	}
	kind := "arrival"
	if j.backfill {
		kind = "backfill"
	}
	switch {
	case err != nil && ctx.Err() == nil:
		log.Printf("senders %s: the %s pass couldn't list mail", j.account, kind)
	case failed > 0:
		log.Printf("senders %s: %s pass, %d checked, %d failed", j.account, kind, checked, failed)
	}
}

// arriveSenders checks the account's mail changed since its place that
// no pass has listed before and that arrived within avatarArrival, and
// the checks that failed before. Spam and trash are listed as any mail
// is, so taking mail out of them is no arrival. With no place of this
// database's, it is a backfill, which takes one.
func (s *Server) arriveSenders(ctx context.Context, acct notmuch.Account) (checked, failed int, err error) {
	rev, err := acct.Revision(ctx)
	if err != nil {
		return 0, 0, err
	}
	s.passes.mu.Lock()
	place := s.passes.place[acct.Name]
	s.passes.mu.Unlock()
	from, ok := placeIn(place, rev)
	if !ok {
		return s.backfillSenders(ctx, acct)
	}
	dated := s.now().Add(-avatarArrivalDated).Unix()
	listed, err := acct.AllMessageIDs(ctx, "lastmod:"+strconv.FormatInt(from, 10)+".. and date:@"+strconv.FormatInt(dated, 10)+"..")
	if err != nil {
		return 0, 0, err
	}
	s.passes.mu.Lock()
	seen := s.passes.seenLocked(acct.Name)
	var fresh []string
	for _, id := range listed {
		if !seen.has(id) {
			fresh = append(fresh, id)
		}
	}
	retry := s.passes.retry[acct.Name]
	delete(s.passes.retry, acct.Name)
	s.passes.mu.Unlock()
	// What the listing gave is held to avatarArrival; a retry isn't,
	// since a pass, not the reader, put it there.
	ids := slices.Clone(fresh)
	listedNow := map[string]bool{}
	windowed := map[string]bool{}
	for _, id := range fresh {
		listedNow[id] = true
		if _, again := retry[id]; !again {
			windowed[id] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(retry)) {
		if !listedNow[id] {
			ids = append(ids, id)
		}
	}
	checks, err := s.senderChecks(ctx, acct, ids, windowed)
	if err != nil {
		// No lookup ran: the retries keep their tries, and nothing is
		// seen, so the next pass lists it all again.
		s.passes.mu.Lock()
		for id, n := range retry {
			s.passes.retryLocked(acct.Name, id, n)
		}
		s.passes.mu.Unlock()
		return 0, 0, err
	}
	s.passes.markSeen(acct.Name, fresh)
	failed = s.runChecks(ctx, acct, checks, retry)
	s.passes.mu.Lock()
	if s.passes.place == nil {
		s.passes.place = map[string]string{}
	}
	s.passes.place[acct.Name] = rev
	s.passes.mu.Unlock()
	return len(checks), failed, nil
}

// backfillSenders checks the account's inbox and its last
// avatarBackfillDays, spam and trash included, newest first,
// avatarBackfill messages at most, whose sender has a photo and no
// verdict; what it lists is seen. It gives the arrival pass its place
// first if it has none of this database's: from there on, what arrives
// is the arrival pass's.
func (s *Server) backfillSenders(ctx context.Context, acct notmuch.Account) (checked, failed int, err error) {
	rev, err := acct.Revision(ctx)
	if err != nil {
		return 0, 0, err
	}
	s.passes.mu.Lock()
	if _, ok := placeIn(s.passes.place[acct.Name], rev); !ok {
		if s.passes.place == nil {
			s.passes.place = map[string]string{}
		}
		s.passes.place[acct.Name] = rev
	}
	s.passes.mu.Unlock()
	since := s.now().Add(-avatarBackfillDays * 24 * time.Hour).Unix()
	ids, err := acct.AllMessageIDsPage(ctx, "tag:inbox or date:@"+strconv.FormatInt(since, 10)+"..", notmuch.SearchOpts{Limit: avatarBackfill})
	if err != nil {
		return 0, 0, err
	}
	checks, err := s.senderChecks(ctx, acct, ids, nil)
	if err != nil {
		return 0, 0, err
	}
	s.passes.markSeen(acct.Name, ids)
	return len(checks), s.runChecks(ctx, acct, checks, nil), nil
}

// placeIn is the lastmod a place names if it is rev's database's and not
// ahead of it.
func placeIn(place, rev string) (int64, bool) {
	pu, pl, ok1 := strings.Cut(place, " ")
	ru, rl, ok2 := strings.Cut(rev, " ")
	if !ok1 || !ok2 || pu == "" || pu != ru {
		return 0, false
	}
	from, err1 := strconv.ParseInt(pl, 10, 64)
	at, err2 := strconv.ParseInt(rl, 10, 64)
	if err1 != nil || err2 != nil || from < 0 || from > at {
		return 0, false
	}
	return from, true
}

// senderCheck is one message's sender to verify.
type senderCheck struct {
	id, addr, key string
	files         []string
}

// senderChecks reads ids's headers, in ids's order, and keeps each
// message whose sender isn't the user, has a photo in some account's
// index and has no verdict; of those windowed, only one whose oldest
// file is within avatarArrival.
func (s *Server) senderChecks(ctx context.Context, acct notmuch.Account, ids []string, windowed map[string]bool) ([]senderCheck, error) {
	var ask []string
	for _, id := range ids {
		if pageID(id) {
			ask = append(ask, id)
		}
	}
	byID := map[string]notmuch.Message{}
	for _, c := range chunkIDs(ask) {
		msgs, err := acct.Headers(ctx, notmuch.IDsQuery(c))
		if err != nil {
			return nil, err
		}
		for _, m := range msgs {
			byID[m.ID] = m
		}
	}
	now := s.now()
	var out []senderCheck
	for _, id := range ask {
		m, ok := byID[id]
		if !ok {
			continue
		}
		delete(byID, id)
		_, addr := splitAddress(m.Headers["From"])
		if addr == "" || s.own(addr) || s.photoOf(acct.Name, addr) == "" {
			continue
		}
		key := senderKey(acct.Name, m.ID, m.Filename, addr)
		if _, known := s.senders.get(key); known {
			continue
		}
		if windowed[id] {
			t, ok := oldestFile(acct.Maildir, m.Filename)
			if !ok || now.Sub(t) > avatarArrival {
				continue
			}
		}
		out = append(out, senderCheck{id: m.ID, addr: addr, key: key, files: m.Filename})
	}
	return out, nil
}

// oldestFile is the oldest of a message's files' times.
func oldestFile(maildir string, files []string) (time.Time, bool) {
	var oldest time.Time
	for _, name := range files {
		f, err := unsub.Open(maildir, name)
		if err != nil {
			return time.Time{}, false
		}
		fi, err := f.Stat()
		f.Close()
		if err != nil {
			return time.Time{}, false
		}
		if t := fi.ModTime(); oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
	}
	return oldest, !oldest.IsZero()
}

// runChecks verifies checks, avatarChecks at once and each within
// s.checkTime, in order, and records each verdict. A check that fails is
// no verdict: it is queued for the next arrival passes with a try fewer
// (retry is what this pass was given, tries left by id), and failed
// counts them. A retry spends a try only on a check that ran: one ctx
// ended before it started keeps its tries.
func (s *Server) runChecks(ctx context.Context, acct notmuch.Account, checks []senderCheck, retry map[string]int) (failed int) {
	slots := make(chan struct{}, avatarChecks)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i, c := range checks {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			s.passes.mu.Lock()
			for _, c := range checks[i:] {
				if n, ok := retry[c.id]; ok {
					s.passes.retryLocked(acct.Name, c.id, n)
				}
			}
			s.passes.mu.Unlock()
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			cctx, cancel := context.WithTimeout(ctx, s.checkTime)
			defer cancel()
			v, err := func() (v bool, err error) {
				defer func() {
					if recover() != nil {
						err = errCheckPanic
					}
				}()
				return attention.VerifiedSender(cctx, s.unsubDKIM, acct.Maildir, c.files, c.addr)
			}()
			if err == nil {
				s.senders.put(c.key, v)
				return
			}
			mu.Lock()
			failed++
			mu.Unlock()
			left := avatarRetries
			if n, ok := retry[c.id]; ok {
				left = n - 1
			}
			s.passes.mu.Lock()
			s.passes.retryLocked(acct.Name, c.id, left)
			s.passes.mu.Unlock()
		}()
	}
	wg.Wait()
	return failed
}

var errCheckPanic = errors.New("web: a sender check panicked")

// retryLocked queues id's check for the next arrival passes with tries
// left, under p.mu; none left is none queued. One queued already keeps
// the fewer, so a backfill's failure never gives a check more tries. At
// most avatarBackfill an account.
func (p *senderPasses) retryLocked(account, id string, tries int) {
	if tries <= 0 {
		return
	}
	if p.retry == nil {
		p.retry = map[string]map[string]int{}
	}
	r := p.retry[account]
	if r == nil {
		r = map[string]int{}
		p.retry[account] = r
	}
	if n, ok := r[id]; ok {
		r[id] = min(n, tries)
	} else if len(r) < avatarBackfill {
		r[id] = tries
	}
}
