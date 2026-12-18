package web

// Senders' photos on the phone (docs/contacts.md C5–C7): GET /avatar
// serves a photo the named account's contacts index names, and the
// phone's thread card shows one only for a message whose sender verified
// as attention's does, or by Google Workspace's default signature
// (attention.VerifiedPhotoSender), or for the user's own sent mail
// (ownSent), which needs no check. Verifying is the
// passes' (RunSenders): at arrival, kicked after a sync as the image
// prefetch is, and a backfill at start, after each account's first sync
// and whenever a contacts index changes. A render only reads their
// verdicts.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	// avatarRetries is how many arrival passes try a failed check again;
	// a backfill tries every message with no verdict anyway.
	avatarRetries = 3
	// avatarSlack is how far before the last pass's start an arrival pass
	// still takes a file: lieer dates a file by Gmail's internalDate, so
	// mail Gmail received while an earlier sync ran is older than that
	// sync's pass. Never before the process's start (senderPlace.start).
	avatarSlack = 15 * time.Minute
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

// ownSent reports whether a message is the user's own sent mail: From is
// the account's own address and it carries Gmail's SENT label, which only
// mail sent from the account has (C6). Its stored copy is unsigned, so it
// shows the user's photo with no check; From the user's address without
// the label may be forged, and is checked as any sender is.
func ownSent(acct notmuch.Account, addr string, tags []string) bool {
	return acct.Email != "" && strings.EqualFold(addr, acct.Email) && slices.Contains(tags, "sent")
}

// avatars gives each card on the phone whose sender has a photo and a
// verdict that it verifies its Avatar, and the user's own sent mail its
// photo without one. msgs[i] is views[i]'s message. It
// only reads verdicts: no verdict yet is initials, and a render never
// waits on a check nor starts one (docs/contacts.md C7: a check is a DNS
// lookup the sender may see, so it happens when mail arrives).
func (s *Server) avatars(acct notmuch.Account, msgs []*notmuch.Message, views []messageView) {
	if s.Contacts == nil {
		return
	}
	for i := range views {
		v := &views[i]
		if v.FromAddr == "" {
			continue
		}
		src := s.photoOf(acct.Name, v.FromAddr)
		if src == "" {
			continue
		}
		m := msgs[i]
		if ownSent(acct, v.FromAddr, m.Tags) {
			v.Avatar = src
			continue
		}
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
	// place is each account's arrival pass's place.
	place map[string]senderPlace
	// retry is each account's messages whose check failed, and the
	// arrival passes left to try them.
	retry map[string]map[string]int
	// taken is each account's messages an arrival pass has taken, by the
	// oldest file's time, so a tag write inside avatarSlack never takes
	// one again; a pass drops those its own window no longer reaches.
	taken map[string]map[string]time.Time
	// landed is the accounts whose first sync since start has asked for
	// their arrival pass, and so for their one backfill after it.
	landed map[string]bool
	// passed runs after each job; tests only.
	passed func(senderJob)
}

// senderPlace is where an account's next arrival pass starts: rev, the
// "uuid lastmod" the last one listed to, began, the moment it read it,
// and start, the moment the backfill that gave the arrival passes their
// first place read its own. The next pass takes a file written after
// began less avatarSlack, never one written before start: what came
// before start, while pneu was down or since it started, is the
// backfills' (docs/contacts.md C7), so the first pass has no slack.
type senderPlace struct {
	rev          string
	began, start time.Time
}

// since is the time a file must be written after to be the next arrival
// pass's.
func (p senderPlace) since() time.Time {
	if t := p.began.Add(-avatarSlack); t.After(p.start) {
		return t
	}
	return p.start
}

// valid reports whether p is a place in rev's database, and the lastmod
// it names.
func (p senderPlace) valid(rev string) (int64, bool) {
	from, ok := placeIn(p.rev, rev)
	return from, ok && !p.began.IsZero() && !p.start.IsZero()
}

// ArriveSenders asks for an arrival pass of account: gmi's OnSynced, as
// the image prefetch is kicked. The account's first since start asks for
// a backfill after it too: what that sync pulled came while pneu was
// down, and its files are older than start. It never blocks; a job
// already waiting is that one.
func (s *Server) ArriveSenders(account string) {
	if _, ok := s.byName[account]; !ok {
		return
	}
	s.passes.ask(senderJob{account: account})
	s.passes.mu.Lock()
	first := !s.passes.landed[account]
	if first {
		if s.passes.landed == nil {
			s.passes.landed = map[string]bool{}
		}
		s.passes.landed[account] = true
	}
	s.passes.mu.Unlock()
	if first {
		s.passes.ask(senderJob{account: account, backfill: true})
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

// arriveSenders checks the account's mail that arrived since its place,
// and the checks that failed before. What changed since the place (spam
// and trash included, so taking mail out of them is listed as any
// change is) is only where it looks; it takes a message only if its
// oldest file was written after the place's since (arrivals), and no
// arrival pass has taken it before. A read, a star, an archive or a
// label pulled changes tags, never a file, so none makes a check, which
// would tell the sender when. With no place of this database's, it is a
// backfill, which takes one.
func (s *Server) arriveSenders(ctx context.Context, acct notmuch.Account) (checked, failed int, err error) {
	rev, err := acct.Revision(ctx)
	if err != nil {
		return 0, 0, err
	}
	began := s.now()
	s.passes.mu.Lock()
	place, ok := s.passes.place[acct.Name]
	s.passes.mu.Unlock()
	from, ok2 := place.valid(rev)
	if !ok || !ok2 {
		return s.backfillSenders(ctx, acct)
	}
	since := place.since()
	_, at, _ := strings.Cut(rev, " ")
	found, err := arrivals(ctx, acct, "lastmod:"+strconv.FormatInt(from, 10)+".."+at, since)
	if err != nil {
		return 0, 0, err
	}
	s.passes.mu.Lock()
	taken := s.passes.taken[acct.Name]
	for id, t := range taken {
		if !t.After(since) {
			delete(taken, id)
		}
	}
	var fresh []string
	var took []arrival
	for _, a := range found {
		if _, ok := taken[a.id]; !ok {
			fresh = append(fresh, a.id)
			took = append(took, a)
		}
	}
	retry := s.passes.retry[acct.Name]
	delete(s.passes.retry, acct.Name)
	s.passes.mu.Unlock()
	// A retry listed again is checked once, as the retry it is.
	ids := slices.Clone(fresh)
	for _, id := range slices.Sorted(maps.Keys(retry)) {
		if !slices.Contains(fresh, id) {
			ids = append(ids, id)
		}
	}
	checks, err := s.senderChecks(ctx, acct, ids)
	if err != nil {
		// No lookup ran: the retries keep their tries, and the place
		// stays, so the next pass looks at it all again.
		s.passes.mu.Lock()
		for id, n := range retry {
			s.passes.retryLocked(acct.Name, id, n)
		}
		s.passes.mu.Unlock()
		return 0, 0, err
	}
	failed = s.runChecks(ctx, acct, checks, retry)
	s.passes.mu.Lock()
	s.passes.place[acct.Name] = senderPlace{rev: rev, began: began, start: place.start}
	if len(took) > 0 {
		if s.passes.taken == nil {
			s.passes.taken = map[string]map[string]time.Time{}
		}
		if s.passes.taken[acct.Name] == nil {
			s.passes.taken[acct.Name] = map[string]time.Time{}
		}
		for _, a := range took {
			s.passes.taken[acct.Name][a.id] = a.at
		}
	}
	s.passes.mu.Unlock()
	return len(checks), failed, nil
}

// errShifted: the database changed under an arrival pass's listing; the
// pass stops and the next looks again from the same place.
var errShifted = errors.New("web: the arrivals' listing changed under it")

// arrival is a message an arrival pass found, and its oldest file's
// time.
type arrival struct {
	id string
	at time.Time
}

// arrivals is the messages query matches whose every file was written
// after since, newest first, from the files' times alone: no header is
// read to decide. Each message's first file is stated first, and only
// for one written after since are its other files listed. query must
// match only messages changed by now (a lastmod range ending at a
// revision already read), so the two listings of it can only lose
// messages, and an equal count is the same messages in the same order.
func arrivals(ctx context.Context, acct notmuch.Account, query string, since time.Time) ([]arrival, error) {
	firsts, err := acct.AllFiles(ctx, query, true)
	if err != nil {
		return nil, err
	}
	files, err := openMaildir(acct.Maildir)
	if err != nil {
		return nil, err
	}
	defer files.close()
	var maybe []int
	for i, f := range firsts {
		if t, ok := files.oldest([]string{f}); ok && t.After(since) {
			maybe = append(maybe, i)
		}
	}
	if len(maybe) == 0 {
		return nil, nil
	}
	ids, err := acct.AllMessageIDs(ctx, query)
	if err != nil {
		return nil, err
	}
	if len(ids) != len(firsts) {
		return nil, errShifted
	}
	var out []arrival
	for _, i := range maybe {
		if !pageID(ids[i]) {
			continue
		}
		all, err := acct.AllFiles(ctx, notmuch.IDsQuery(ids[i:i+1]), false)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(all, firsts[i]) {
			return nil, errShifted
		}
		if t, ok := files.oldest(all); ok && t.After(since) {
			out = append(out, arrival{id: ids[i], at: t})
		}
	}
	return out, nil
}

// backfillSenders checks the account's inbox and its last
// avatarBackfillDays, spam and trash included, newest first,
// avatarBackfill messages at most, whose sender has a photo and no
// verdict. It gives the arrival pass its place first if it has none of
// this database's: from there on, what arrives is the arrival pass's.
func (s *Server) backfillSenders(ctx context.Context, acct notmuch.Account) (checked, failed int, err error) {
	rev, err := acct.Revision(ctx)
	if err != nil {
		return 0, 0, err
	}
	began := s.now()
	s.passes.mu.Lock()
	place, ok := s.passes.place[acct.Name]
	if _, ok2 := place.valid(rev); !ok || !ok2 {
		if s.passes.place == nil {
			s.passes.place = map[string]senderPlace{}
		}
		s.passes.place[acct.Name] = senderPlace{rev: rev, began: began, start: began}
	}
	s.passes.mu.Unlock()
	since := s.now().Add(-avatarBackfillDays * 24 * time.Hour).Unix()
	ids, err := acct.AllMessageIDsPage(ctx, "tag:inbox or date:@"+strconv.FormatInt(since, 10)+"..", notmuch.SearchOpts{Limit: avatarBackfill})
	if err != nil {
		return 0, 0, err
	}
	checks, err := s.senderChecks(ctx, acct, ids)
	if err != nil {
		return 0, 0, err
	}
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
// message that isn't the user's own sent mail (ownSent: no check), whose
// sender has a photo in some account's index and has no verdict.
func (s *Server) senderChecks(ctx context.Context, acct notmuch.Account, ids []string) ([]senderCheck, error) {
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
	var out []senderCheck
	for _, id := range ask {
		m, ok := byID[id]
		if !ok {
			continue
		}
		delete(byID, id)
		_, addr := splitAddress(m.Headers["From"])
		if addr == "" || ownSent(acct, addr, m.Tags) || s.photoOf(acct.Name, addr) == "" {
			continue
		}
		key := senderKey(acct.Name, m.ID, m.Filename, addr)
		if _, known := s.senders.get(key); known {
			continue
		}
		out = append(out, senderCheck{id: m.ID, addr: addr, key: key, files: m.Filename})
	}
	return out, nil
}

// maildirFiles states files notmuch named inside one account's maildir,
// through os.Root and never following a link, as unsub.Open reaches them.
type maildirFiles struct {
	root *os.Root
	dirs []string // the maildir as configured, and as its links resolve
}

func openMaildir(maildir string) (*maildirFiles, error) {
	if !filepath.IsAbs(maildir) {
		return nil, errors.New("web: the maildir isn't an absolute path")
	}
	root, err := os.OpenRoot(maildir)
	if err != nil {
		return nil, err
	}
	m := &maildirFiles{root: root, dirs: []string{filepath.Clean(maildir)}}
	if real, err := filepath.EvalSymlinks(maildir); err == nil && real != m.dirs[0] {
		m.dirs = append(m.dirs, real)
	}
	return m, nil
}

func (m *maildirFiles) close() { m.root.Close() }

// oldest is the oldest of files's modification times, false when any of
// them isn't a regular file inside the maildir.
func (m *maildirFiles) oldest(files []string) (time.Time, bool) {
	var oldest time.Time
	for _, name := range files {
		rel, ok := "", false
		for _, d := range m.dirs {
			if r, err := filepath.Rel(d, name); err == nil && filepath.IsAbs(name) && filepath.IsLocal(r) {
				rel, ok = r, true
				break
			}
		}
		if !ok {
			return time.Time{}, false
		}
		fi, err := m.root.Lstat(rel)
		if err != nil || !fi.Mode().IsRegular() {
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
// no verdict: it is queued for the next arrival passes (retry is what
// this pass was given, tries left by id), and failed counts them. A
// retry spends a try only on a lookup that ran: one whose ctx ended
// before it started, or whose file was gone before any lookup (renamed
// since its headers were read), keeps its tries.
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
			var looked atomic.Bool
			dkim := s.unsubDKIM
			if dkim != nil && dkim.LookupTXT != nil {
				lookup := dkim.LookupTXT
				dkim = &unsub.Verifier{LookupTXT: func(ctx context.Context, name string) ([]string, error) {
					looked.Store(true)
					return lookup(ctx, name)
				}}
			}
			v, err := func() (v bool, err error) {
				defer func() {
					if recover() != nil {
						err = errCheckPanic
					}
				}()
				return attention.VerifiedPhotoSender(cctx, dkim, acct.Maildir, c.files, c.addr)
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
				left = n
				if looked.Load() {
					left--
				}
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
