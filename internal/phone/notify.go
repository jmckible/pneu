package phone

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/netip"
	"net/url"
	"regexp"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/peer"
	"github.com/jmckible/pneu/internal/tailscale"
	"github.com/jmckible/pneu/internal/web"
	"github.com/jmckible/pneu/internal/webpush"
)

// Notifications (docs/phone.md, "Web Push" and "As built: step 5a"): the
// subscriptions a phone's page hands over, the confirmation that makes
// one the phone's, and the two sends this step makes, the confirmation's
// number and `pneu phone test`'s fixed text. Nothing here carries mail.
//
// nmu orders subs.json, the VAPID key and the sends. It is never taken
// while mu or pmu is held; under it, mu is taken only briefly, to read the
// live generation (recordNamed).

// The confirmation's bounds: ten minutes and three wrong numbers end a
// pending subscription, and a pairing gets a new pending one at most
// once per PendingGap and NotifyDailyCap times a UTC day (each new one
// sends a notification), whatever was turned off or refused meanwhile.
const (
	NotifyWindow   = 10 * time.Minute
	PendingGap     = 30 * time.Second
	NotifyDailyCap = 10
	// sendBackoffMin and sendBackoffMax space the confirmation's retries
	// after 429, 5xx or no answer, when the push service names no longer
	// wait itself.
	sendBackoffMin = 5 * time.Second
	sendBackoffMax = time.Minute
)

// Sender sends one Web Push message: *webpush.Client, or a test's.
type Sender interface {
	Send(ctx context.Context, s webpush.Subscription, m webpush.Message) error
}

// sendJob is a send in flight: a pending subscription's confirmation,
// pneu phone test's, a mail notification or an account's sickness
// (buzz.go). It is in the registry (nsends) from before its first
// transmission until it has finished, cancelled or not, so a revocation
// finds and joins it however often it asks. Only a confirmation goes to
// a pending subscription; every other kind only to the active one.
type sendJob struct {
	name, session string
	version       uint64
	kind          jobKind
	ctx           context.Context
	cancel        context.CancelFunc
	done          chan struct{}

	// A mail notification's account and message, or a sickness's
	// account, state and since; the key it was reserved under.
	account, msg string
	state        Sickness
	since        time.Time
	obs          sickObs
	key          *webpush.Key
}

type jobKind int

const (
	jobConfirm jobKind = iota
	jobTest
	jobMail
	jobSick
)

// errNotifyOff: notifications can't be had (no key, or subs.json can't
// be read or written).
var errNotifyOff = errors.New("notifications are unavailable: see the daemon's log")

// ---- the file and the key ----------------------------------------------------

// loadSubs reads subs.json at Start. A file that can't be read leaves
// notifications unavailable until a restart reads it, never overwritten;
// one that isn't there is none.
func (s *Server) loadSubs() {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	b, err := readPrivate(s.store.path(SubsFile), MaxSubsFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.nsubs = subsMap{}
	case err != nil:
		log.Printf("phone: %s can't be read; notifications are off until pneu restarts with it fixed or removed", SubsFile)
		s.nbroken = true
		return
	default:
		m, err := parseSubs(b)
		if err != nil {
			log.Printf("phone: %s isn't one pneu wrote (%v); notifications are off until pneu restarts with it fixed or removed", SubsFile, err)
			s.nbroken = true
			return
		}
		s.nsubs = m
	}
	s.nread = true
}

// saveSubsLocked writes m and makes it the live set; on failure nothing
// changes. Nothing is written once Close has begun (nclosed): the file
// is a successor's as soon as daemon.lock goes, and a call that outlives
// Close (a wake) must not put a stale set over it.
func (s *Server) saveSubsLocked(m subsMap) error {
	if !s.nread || s.nbroken || s.nclosed {
		return errNotifyOff
	}
	b, err := encodeSubs(m)
	if err == nil {
		err = s.writeSubs(s.store.path(SubsFile), b)
	}
	if err != nil {
		log.Printf("phone: couldn't write %s: %v", SubsFile, err)
		return errNotifyOff
	}
	s.nsubs = m
	return nil
}

// keyLocked is the VAPID key and its sender, made or read at first need.
// Taking it drops every subscription made under another key: such a one
// is dead (docs/phone.md, "State").
func (s *Server) keyLocked() (*webpush.Key, Sender, error) {
	if s.nkey != nil {
		return s.nkey, s.nsender, nil
	}
	if !s.nread || s.nbroken {
		return nil, nil, errNotifyOff
	}
	k, err := webpush.LoadOrCreateKey(s.store.Dir)
	if err != nil {
		log.Printf("phone: the VAPID key: %v; notifications are unavailable", err)
		return nil, nil, errNotifyOff
	}
	snd, err := s.newSender(k)
	if err != nil {
		log.Printf("phone: the push sender: %v; notifications are unavailable", err)
		return nil, nil, errNotifyOff
	}
	fp := k.Fingerprint()
	next := s.nsubs.clone()
	dropped := 0
	for _, p := range next {
		if p.Active != nil && p.Active.Key != fp {
			p.Active = nil
			dropped++
		}
		if p.Pending != nil && p.Pending.Key != fp {
			p.Pending = nil
			dropped++
		}
	}
	if dropped > 0 {
		if err := s.saveSubsLocked(next); err != nil {
			return nil, nil, err
		}
		log.Printf("phone: dropped %d subscription(s) made under another VAPID key", dropped)
	}
	s.nkey, s.nsender = k, snd
	return k, snd, nil
}

// pruneSubs drops the subscriptions of every phone that isn't paired in
// the live generation as the record they were taken under (removed,
// re-added, being paired again), and cancels and joins every send taken
// under such a pairing, within wait: those cancelled earlier and still
// running too, so a reload repeated after a timeout joins what the first
// left. A reload calls it before its ack, Start after the first
// generation.
func (s *Server) pruneSubs(wait time.Duration) error {
	jobs, err := s.pruneSubsLocked()
	if !s.joinJobs(jobs, wait) {
		return fmt.Errorf("phone: a notification send still running after %v", wait)
	}
	return err
}

func (s *Server) pruneSubsLocked() ([]*sendJob, error) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	var jobs []*sendJob
	for j := range s.nsends {
		if !s.keeps(j.name, j.session) {
			j.cancel()
			jobs = append(jobs, j)
		}
	}
	if !s.nread || s.nbroken {
		// Nothing is sent while subs.json can't be read, and a restart
		// that reads it prunes it against the generation then live.
		return jobs, nil
	}
	next := s.nsubs.clone()
	var gone []string
	for name, p := range next {
		if !s.keeps(name, p.Session) {
			delete(next, name)
			gone = append(gone, name)
		}
	}
	if len(gone) == 0 {
		return jobs, nil
	}
	if err := s.saveSubsLocked(next); err != nil {
		return jobs, err
	}
	for _, n := range gone {
		log.Printf("phone %s: removed or paired again; its notification subscriptions are deleted", n)
	}
	return jobs, nil
}

// keeps reports whether name is paired in the live generation, with
// session as its session hash ("": any).
func (s *Server) keeps(name, session string) bool {
	r, ok := s.recordNamed(name)
	return ok && r.State == Paired && (session == "" || equalHex(r.Session, session))
}

// joinJobs waits for each job to end, within wait.
func (s *Server) joinJobs(jobs []*sendJob, wait time.Duration) bool {
	deadline := time.After(wait)
	for _, j := range jobs {
		select {
		case <-j.done:
		case <-deadline:
			return false
		}
	}
	return true
}

// closeSends stops every send for Close: no new one starts, each in
// flight is cancelled, and all are joined by deadline.
func (s *Server) closeSends(deadline time.Time) bool {
	s.nmu.Lock()
	s.nclosed = true
	var jobs []*sendJob
	for j := range s.nsends {
		j.cancel()
		jobs = append(jobs, j)
	}
	s.nmu.Unlock()
	if !s.joinJobs(jobs, time.Until(deadline)) {
		return false
	}
	select {
	case <-waitChan(&s.nwg):
		return true
	case <-time.After(time.Until(deadline)):
		return false
	}
}

// recoverSubs discards, at Start and before any confirmation can be
// asked for, every pending subscription the file holds: one inherited
// from another process is never confirmable (a wake or a discard that
// process couldn't write, a stop mid-try), and the phone turns
// notifications on again. If the discard can't be written they are
// dropped in memory all the same, and the file is never read again
// while this process runs, so they stay refused until a write carries
// their absence.
func (s *Server) recoverSubs() {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if !s.nread || s.nbroken {
		return
	}
	next := s.nsubs.clone()
	n := dropPendings(next)
	if n == 0 {
		return
	}
	if s.saveSubsLocked(next) != nil {
		s.nsubs = next
		log.Printf("phone: %d pending notification subscription(s) from before this start refused, not yet written", n)
		return
	}
	log.Printf("phone: %d pending notification subscription(s) from before this start discarded; the phone turns notifications on again", n)
}

// dropPendings removes every pending subscription from m, in place, and
// says how many it removed.
func dropPendings(m subsMap) int {
	n := 0
	for _, p := range m {
		if p.Pending != nil {
			p.Pending = nil
			n++
		}
	}
	return n
}

// ---- the page's side (web.PhoneNotify) ---------------------------------------

var _ web.PhoneNotify = (*Server)(nil)

// entryLocked is id's subscriptions, nil for none or another pairing's.
func (s *Server) entryLocked(id web.PhoneID) *phoneSubs {
	p := s.nsubs[id.Name]
	if p == nil || !equalHex(p.Session, id.Session) {
		return nil
	}
	return p
}

// viewLocked is the page's view of id's notifications.
func (s *Server) viewLocked(id web.PhoneID, key *webpush.Key) web.NotifyView {
	v := web.NotifyView{State: web.NotifyOff, Name: id.Name}
	if key == nil {
		v.State = web.NotifyUnavailable
		return v
	}
	v.Key = key.PublicKey()
	p := s.entryLocked(id)
	if p == nil {
		return v
	}
	now := s.now()
	v.Active = p.Active != nil
	if q := p.Pending; q != nil && now.Before(q.Expires) && q.Tries < control.PhoneTries {
		if q.Sent == SentFailed {
			v.State = web.NotifyBroken
		} else {
			v.State, v.Sent = web.NotifyWaiting, q.Sent
		}
		return v
	}
	switch {
	case p.Active == nil:
	case p.Active.Broken:
		v.State = web.NotifyBroken
	default:
		v.State = web.NotifyOn
	}
	return v
}

// NotifyState is the page's state call. It is the key's first need: the
// page subscribes with its public half.
func (s *Server) NotifyState(id web.PhoneID) (v web.NotifyView) {
	defer s.contain("notify state")
	v = web.NotifyView{State: web.NotifyUnavailable, Name: id.Name}
	if !id.Paired || !s.running() {
		return v
	}
	s.nmu.Lock()
	defer s.nmu.Unlock()
	k, _, err := s.keyLocked()
	if err != nil {
		return v
	}
	return s.viewLocked(id, k)
}

// endpointHostRE is a push host's shape, for the one log line a refused
// subscription gets (docs/phone.md, "Accepting a subscription": the
// first real one settles the list, logging the host and nothing else).
var endpointHostRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?$`)

// Subscribe is the page's subscribe: ParseSubscription is the only way
// in. The same subscription as the active or pending one changes
// nothing; another becomes the pending one, written before its number
// is sent, replacing any pending one. The old active one stays until
// the new one is confirmed.
func (s *Server) Subscribe(id web.PhoneID, in web.NotifySub) (v web.NotifyView, err error) {
	defer s.containErr("subscribe", &err)
	v = web.NotifyView{State: web.NotifyUnavailable, Name: id.Name}
	if !id.Paired || !s.running() {
		return v, web.ErrNotifyUnavailable
	}
	ws, perr := webpush.ParseSubscription(in.Endpoint, in.P256DH, in.Auth)
	if perr != nil {
		host := "?"
		if u, err := url.Parse(in.Endpoint); err == nil && u.Scheme == "https" && endpointHostRE.MatchString(u.Hostname()) {
			host = u.Hostname()
		}
		log.Printf("phone %s: refused a subscription (push host %s)", id.Name, host)
		s.nmu.Lock()
		defer s.nmu.Unlock()
		if k, _, err := s.keyLocked(); err == nil {
			v = s.viewLocked(id, k)
		}
		return v, web.ErrNotifyBad
	}
	s.nmu.Lock()
	defer s.nmu.Unlock()
	k, snd, kerr := s.keyLocked()
	if kerr != nil {
		return v, web.ErrNotifyUnavailable
	}
	v = s.viewLocked(id, k)
	if in.Key != "" && in.Key != k.PublicKey() {
		return v, web.ErrNotifyStaleKey
	}
	if s.nclosed || !s.keeps(id.Name, id.Session) {
		return v, web.ErrNotifyUnavailable
	}
	now := s.now()
	cur := s.entryLocked(id)
	if cur != nil {
		live := cur.Pending != nil && now.Before(cur.Pending.Expires)
		if live && cur.Pending.same(ws) {
			return v, nil
		}
		if cur.Active != nil && cur.Active.same(ws) && !(in.Tap && cur.Active.Broken) {
			if !live && cur.Pending == nil {
				return v, nil
			}
			// The phone holds its active subscription again: a pending
			// one it no longer holds goes.
			next := s.nsubs.clone()
			next[id.Name].Pending = nil
			if err := s.saveSubsLocked(next); err != nil {
				return v, web.ErrNotifyUnavailable
			}
			s.cancelConfirmLocked(id.Name)
			return s.viewLocked(id, k), nil
		}
	}
	if !in.Tap && (cur == nil || cur.Active == nil) {
		// A page opening hands over what its browser holds: only a
		// subscription the platform changed under an active one is
		// confirmed again unasked. Anything else waits for a tap on
		// Turn on, so an unconfirmed one doesn't buzz at every open.
		return v, nil
	}
	day := now.UTC().Format(time.DateOnly)
	sends := 0
	if cur != nil {
		// A clock stepped back keeps the gap and the later day's count,
		// within bounds: a Last more than a gap ahead, or a Day more than
		// a day ahead, is a clock that was wrong, not a reason to refuse
		// until it comes round again, and the next pending rewrites both.
		if wait := cur.Last.Add(PendingGap).Sub(now); wait > 0 && wait <= 2*PendingGap {
			v.Wait = int((wait + time.Second - 1) / time.Second)
			return v, web.ErrNotifyWait
		}
		if cur.Day >= day && cur.Day <= now.UTC().AddDate(0, 0, 1).Format(time.DateOnly) {
			day, sends = cur.Day, cur.Sends
		}
		if sends >= NotifyDailyCap {
			v.Wait = int(max(nextUTCDay(now, day).Sub(now), PendingGap) / time.Second)
			if sends == NotifyDailyCap {
				log.Printf("phone %s: %d new subscriptions today; no more until the next UTC day", id.Name, NotifyDailyCap)
			}
			return v, web.ErrNotifyWait
		}
	}
	next := s.nsubs.clone()
	p := next[id.Name]
	if p == nil || !equalHex(p.Session, id.Session) {
		p = &phoneSubs{Name: id.Name, Session: id.Session, Next: 1}
		next[id.Name] = p
	}
	number, salt, hash := newNumber()
	q := &pending{sub: newSub(ws, p.Next, k.Fingerprint(), now), Salt: salt, Number: hash, Expires: now.Add(s.nwindow), Sent: SentSending}
	p.Next++
	p.Last = now
	p.Day, p.Sends = day, sends+1
	p.Pending = q
	if err := s.saveSubsLocked(next); err != nil {
		return v, web.ErrNotifyUnavailable
	}
	log.Printf("phone %s: a new subscription on %s is pending; its number is on its way", id.Name, ws.Host())
	s.cancelConfirmLocked(id.Name)
	s.startConfirmLocked(id.Name, id.Session, q.Version, ws, snd, number, q.Expires)
	return s.viewLocked(id, k), nil
}

// nextUTCDay is the start of the UTC day after day (as Subscribe writes
// it), or now's if day doesn't parse.
func nextUTCDay(now time.Time, day string) time.Time {
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		d = now.UTC().Truncate(24 * time.Hour)
	}
	return d.AddDate(0, 0, 1)
}

// newSub is a fresh subscription record of ws.
func newSub(ws webpush.Subscription, version uint64, key string, made time.Time) sub {
	return sub{Version: version, Endpoint: ws.Endpoint(), P256DH: ws.P256DH(), Auth: ws.Auth(), Key: key, Made: made, parsed: ws}
}

// Unsubscribe is the page's "Turn notifications off": the phone's
// subscriptions, active and pending, are deleted and its confirmation's
// send stopped. The record stays, its versions, cooldown and day's count
// with it, for as long as the pairing does.
func (s *Server) Unsubscribe(id web.PhoneID) (v web.NotifyView, err error) {
	defer s.containErr("unsubscribe", &err)
	v = web.NotifyView{State: web.NotifyUnavailable, Name: id.Name}
	if !id.Paired || !s.running() {
		return v, web.ErrNotifyUnavailable
	}
	v, jobs, err := s.unsubscribeLocked(id, v)
	s.joinCancelled(jobs, "notifications were turned off")
	return v, err
}

// unsubscribeLocked is Unsubscribe under nmu; the sends it cancelled are
// joined after.
func (s *Server) unsubscribeLocked(id web.PhoneID, v web.NotifyView) (web.NotifyView, []*sendJob, error) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	k, _, kerr := s.keyLocked()
	if kerr != nil {
		return v, nil, web.ErrNotifyUnavailable
	}
	if p := s.entryLocked(id); p != nil && (p.Active != nil || p.Pending != nil) {
		next := s.nsubs.clone()
		next[id.Name].Active, next[id.Name].Pending = nil, nil
		if err := s.saveSubsLocked(next); err != nil {
			return s.viewLocked(id, k), nil, web.ErrNotifyUnavailable
		}
		log.Printf("phone %s: notifications turned off on the phone", id.Name)
	}
	s.cancelConfirmLocked(id.Name)
	return s.viewLocked(id, k), s.cancelActiveLocked(id.Name, nil), nil
}

// newNumber is a six-digit number, its salt and their hash.
func newNumber() (number, salt, hash string) {
	var b [8]byte
	rand.Read(b[:])
	number = fmt.Sprintf("%06d", binary.BigEndian.Uint64(b[:])%1000000)
	salt = randHex(16)
	return number, salt, numberHash(salt, number)
}

func numberHash(salt, number string) string {
	sum := sha256.Sum256([]byte("pneu notify\x00" + salt + "\x00" + number))
	return hex.EncodeToString(sum[:])
}

// ---- sending -------------------------------------------------------------------

// payload is a notification as the worker reads it (phone-worker.js
// payload): v 1, title and body plain text, a tag, the path to open, a
// badge or none (-1).
type payload struct {
	V     int    `json:"v"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag"`
	Path  string `json:"path"`
	Badge *int   `json:"badge,omitempty"`
}

// confirmPayload is the pending subscription's one notification: "pneu"
// and its number, nothing else (docs/phone.md, "Accepting a
// subscription").
func confirmPayload(number string) []byte {
	b, _ := json.Marshal(payload{V: 1, Title: "pneu", Body: "Your number for pneu phone confirm: " + number, Tag: "pneu-confirm", Path: "/"})
	return b
}

// testPayload is `pneu phone test`'s: fixed words and the time it was
// made (the server's local time, to the second), so two tests can be told
// apart on the phone (the device check of tag and Topic replacing one);
// it sets the badge to 1, which the page clears when it opens.
func testPayload(at time.Time) []byte {
	one := 1
	b, _ := json.Marshal(payload{V: 1, Title: "pneu", Body: "Test notification (" + at.Local().Format("3:04:05 PM") + "): pneu reaches this phone.", Tag: "pneu-test", Path: "/", Badge: &one})
	return b
}

// testTopic is every test's Topic: no account is "", so it is no
// thread's, and a newer test replaces an undelivered older one.
func testTopic(k *webpush.Key) string { return k.Topic("", "test") }

// cancelConfirmLocked cancels name's confirmation sends; each stays in
// the registry until it has finished.
func (s *Server) cancelConfirmLocked(name string) {
	for j := range s.nsends {
		if j.name == name && j.kind == jobConfirm {
			j.cancel()
		}
	}
}

// cancelActiveLocked cancels name's sends to its active subscription
// (mail, an account's, a test), all but keep, and returns them for the
// caller to join once it has let nmu go.
func (s *Server) cancelActiveLocked(name string, keep *sendJob) []*sendJob {
	var jobs []*sendJob
	for j := range s.nsends {
		if j.name == name && j.kind != jobConfirm && j != keep {
			j.cancel()
			jobs = append(jobs, j)
		}
	}
	return jobs
}

// activeJoinWait bounds how long turning notifications off, a confirmed
// replacement, a deletion and a wake wait for the sends they cancelled.
// A cancelled send stops at its next step, and current() refuses it
// before any transmission in any case.
const activeJoinWait = 5 * time.Second

// joinCancelled joins jobs cancelled for why, within activeJoinWait,
// logging one that outlasts it.
func (s *Server) joinCancelled(jobs []*sendJob, why string) {
	if !s.joinJobs(jobs, activeJoinWait) {
		log.Printf("phone: a notification send still running %v after %s", activeJoinWait, why)
	}
}

// newJobLocked registers a send for name's subscription version under
// session; nil once Close has begun.
func (s *Server) newJobLocked(name, session string, version uint64, kind jobKind) *sendJob {
	if s.nclosed {
		return nil
	}
	ctx, cancel := context.WithCancel(s.ctx)
	j := &sendJob{name: name, session: session, version: version, kind: kind, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	s.nsends[j] = struct{}{}
	s.nwg.Add(1)
	return j
}

// finishJob takes j out of the registry once it has finished.
func (s *Server) finishJob(j *sendJob) {
	s.nmu.Lock()
	delete(s.nsends, j)
	s.nmu.Unlock()
	j.cancel()
	close(j.done)
	s.nwg.Done()
}

// startConfirmLocked sends the pending subscription version its number
// until the push service accepts it, refuses it for good, or its ten
// minutes end; cancelled by a newer pending one, a removal or Close.
func (s *Server) startConfirmLocked(name, session string, version uint64, sub webpush.Subscription, snd Sender, number string, expires time.Time) {
	j := s.newJobLocked(name, session, version, jobConfirm)
	if j == nil {
		return
	}
	go func() {
		defer s.finishJob(j)
		defer s.contain("notification send")
		s.sendConfirm(j, sub, snd, number, expires)
	}()
}

// The reasons transmit sends nothing.
var (
	errNodeDoubt = errors.New("the phone's node is in doubt")
	errStale     = errors.New("the send's pairing or subscription is no longer the live one")
	errLate      = errors.New("too little of the message's time is left")
)

// current reports whether j may still transmit: not cancelled, its
// pairing paired in the live generation as the session it was taken
// under, and its version still the pending one (a confirmation) or the
// active one, not marked broken (every other kind).
func (s *Server) current(j *sendJob) bool {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if s.nclosed || j.ctx.Err() != nil || !s.keeps(j.name, j.session) {
		return false
	}
	p := s.nsubs[j.name]
	if p == nil || !equalHex(p.Session, j.session) {
		return false
	}
	if j.kind == jobConfirm {
		return p.Pending != nil && p.Pending.Version == j.version
	}
	return p.Active != nil && p.Active.Version == j.version && !p.Active.Broken
}

// transmit is every transmission, the first and each retry: the node
// check of docs/phone.md "Before every send", then current (after it, as
// whois may take seconds), then the TTL from the time left after them,
// so a slow check or a suspend never sends a message past expires (zero:
// none, a test's five minutes).
func (s *Server) transmit(ctx context.Context, j *sendJob, sub webpush.Subscription, snd Sender, payload []byte, expires time.Time) error {
	return s.transmitBuilt(ctx, j, sub, snd, expires, func(context.Context) (webpush.Message, error) {
		return webpush.Message{Payload: payload}, nil
	})
}

// transmitBuilt is transmit with the message built after the checks, so
// what it says is read as late as it can be (a mail notification's
// at-send check); build's error is returned untransmitted.
func (s *Server) transmitBuilt(ctx context.Context, j *sendJob, sub webpush.Subscription, snd Sender, expires time.Time, build func(context.Context) (webpush.Message, error)) error {
	if !s.nodeLive(ctx, j.name) {
		return errNodeDoubt
	}
	if !s.current(j) {
		return errStale
	}
	m, err := build(ctx)
	if err != nil {
		return err
	}
	// Again after the build, which may have taken seconds: a phone that
	// turned notifications off, or confirmed a new subscription, meanwhile
	// gets nothing on the old one.
	if !s.current(j) {
		return errStale
	}
	ttl := 5 * time.Minute
	if !expires.IsZero() {
		left := expires.Sub(s.now())
		if left < time.Second {
			return errLate
		}
		ttl = min(left.Truncate(time.Second), webpush.MaxTTL)
	}
	m.TTL, m.Urgency = ttl, webpush.UrgencyHigh
	return snd.Send(ctx, sub, m)
}

func (s *Server) sendConfirm(j *sendJob, sub webpush.Subscription, snd Sender, number string, expires time.Time) {
	unauthorized := 0
	backoff := s.nbackoff
	for {
		if j.ctx.Err() != nil {
			return
		}
		err := s.transmit(j.ctx, j, sub, snd, confirmPayload(number), expires)
		if j.ctx.Err() != nil {
			return
		}
		wait := backoff
		switch code := webpush.CodeOf(err); {
		case err == nil:
			s.settlePending(j, SentSent, "")
			return
		case errors.Is(err, errStale):
			return
		case errors.Is(err, errLate):
			s.settlePending(j, SentFailed, "its ten minutes ran out before the push service took it")
			return
		case errors.Is(err, errNodeDoubt):
			// No send while the phone's node is in doubt; try again.
		case code == webpush.CodeGone:
			s.dropPending(j)
			return
		case code == webpush.CodeUnauthorized:
			unauthorized++
			if unauthorized < 2 {
				continue // a fresh token: Send makes one every time
			}
			s.settlePending(j, SentFailed, "the push service refused pneu's key twice")
			return
		case code == webpush.CodeRateLimited || code == webpush.CodeUnavailable || code == webpush.CodeNetwork || code == webpush.CodeNotSent || code == webpush.CodeAddress:
			var we *webpush.Error
			if errors.As(err, &we) && we.After > wait {
				wait = we.After
			}
		default:
			s.settlePending(j, SentFailed, "the push service refused it ("+string(code)+")")
			return
		}
		// The next try needs a second of the message's time left after
		// the wait: a Retry-After that reaches the expiry is the end.
		if s.now().Add(wait + time.Second).After(expires) {
			s.settlePending(j, SentFailed, "the push service didn't take it within its ten minutes")
			return
		}
		log.Printf("phone %s: the confirmation's send will be tried again in %v", j.name, wait.Round(time.Second))
		select {
		case <-j.ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(backoff*2, s.nbackoffMax)
	}
}

// pendingOf is j's pending subscription in m, if it is still the one.
func pendingOf(m subsMap, j *sendJob) *phoneSubs {
	p := m[j.name]
	if p == nil || p.Pending == nil || p.Pending.Version != j.version || !equalHex(p.Session, j.session) {
		return nil
	}
	return p
}

// settlePending records the confirmation send's outcome on j's version,
// if it is still the pending one of j's pairing.
func (s *Server) settlePending(j *sendJob, sent, why string) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if s.nclosed || pendingOf(s.nsubs, j) == nil {
		return
	}
	next := s.nsubs.clone()
	next[j.name].Pending.Sent = sent
	if s.saveSubsLocked(next) != nil {
		return
	}
	if sent == SentSent {
		log.Printf("phone %s: the push service accepted the confirmation's number", j.name)
	} else {
		log.Printf("phone %s: the confirmation's number wasn't sent: %s", j.name, why)
	}
}

// dropPending deletes j's version, if it is still the pending one of
// j's pairing: the push service says it is gone.
func (s *Server) dropPending(j *sendJob) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if pendingOf(s.nsubs, j) == nil {
		return
	}
	next := s.nsubs.clone()
	next[j.name].Pending = nil
	if s.saveSubsLocked(next) == nil {
		log.Printf("phone %s: the push service says the pending subscription is gone; deleted", j.name)
	}
}

// statusPeers is the LocalAPI's status with peers (tailscale.Local, the
// fake), which the check before a send reads.
type statusPeers interface {
	StatusPeers(ctx context.Context) (tailscale.Status, error)
}

// nodeLive is the check before every send (docs/phone.md, "Before every
// send"): the record paired in the live generation, tailscaled running,
// its status showing the record's node with an address and a key not
// expired, and whois of that address passing peer.CheckWhoIs against
// this node's user. Any doubt, tailscaled not answering included, is
// false.
func (s *Server) nodeLive(ctx context.Context, name string) bool {
	r, ok := s.recordNamed(name)
	sp, has := s.api.(statusPeers)
	if !ok || r.State != Paired || !has {
		return false
	}
	c, cancel := context.WithTimeout(ctx, tailscale.CallTimeout)
	st, err := sp.StatusPeers(c)
	cancel()
	if err != nil || st.BackendState != tailscale.Running || st.Self.UserID == 0 {
		return false
	}
	now := s.now()
	for _, p := range st.Peer {
		if p.StableID != r.Node {
			continue
		}
		if p.Expired || p.KeyExpiry != nil && !p.KeyExpiry.After(now) || len(p.TailscaleIPs) == 0 {
			return false
		}
		addr := p.TailscaleIPs[0].Unmap()
		c, cancel := context.WithTimeout(ctx, tailscale.CallTimeout)
		w, err := s.api.WhoIs(c, netip.AddrPortFrom(addr, uint16(s.port)))
		cancel()
		return err == nil && peer.CheckWhoIs(w, addr, r.Node, st.Self.UserID) == nil
	}
	return false
}

// ---- the terminal's side -----------------------------------------------------

// NotifyPending is phone-notify-pending: what a number typed now would
// confirm, for the terminal to say before it asks (docs/phone.md,
// "Accepting a subscription"): the pending version, and when a number
// was last confirmed in this pairing and whether that subscription is
// still the active one. Version 0: nothing is waiting.
func (s *Server) NotifyPending(name string) (control.NotifyPending, error) {
	return guarded(s, func() (control.NotifyPending, error) { return s.notifyPending(name) })
}

func (s *Server) notifyPending(name string) (control.NotifyPending, error) {
	if !s.running() {
		return control.NotifyPending{}, errors.New("the phone listener isn't running, or is still starting")
	}
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if !s.nread || s.nbroken {
		return control.NotifyPending{}, errNotifyOff
	}
	p := s.nsubs[name]
	if p == nil || p.Pending == nil || !s.keeps(name, p.Session) || !s.now().Before(p.Pending.Expires) || p.Pending.Tries >= control.PhoneTries {
		return control.NotifyPending{}, nil
	}
	return control.NotifyPending{Version: p.Pending.Version, Confirmed: p.Confirmed, Active: p.Active != nil}, nil
}

// NotifyConfirm is phone-notify-confirm: the number the phone's
// notification showed, typed at the terminal, for the pending version
// the terminal described (any other is refused, untried). Each try is
// written as reserved before it is judged; three wrong ones or ten
// minutes discard the pending subscription. Right, it becomes the active
// one and the old one is deleted.
func (s *Server) NotifyConfirm(name string, version uint64, number string) (left int, err error) {
	left, err = guarded(s, func() (int, error) { return s.notifyConfirm(name, version, number) })
	if errors.Is(err, errClosing) {
		return 0, errConfirmClosing
	}
	return left, err
}

// The confirmation's refusals, in words for the terminal.
var (
	errNoPending = errors.New("no notification number is waiting for this phone: turn notifications on in the app first")
	errExpired   = errors.New("that number's ten minutes are up: turn notifications off and on again in the app")
	errNoTry     = errors.New("couldn't record the try; nothing was judged")
	errChanged   = errors.New("the subscription waiting for this phone isn't the one described: run pneu phone confirm again")
	// errConfirmClosing: the answer didn't come before shutdown; the try
	// may still have been judged.
	errConfirmClosing = control.ErrOutcomeUnknown
)

func (s *Server) notifyConfirm(name string, version uint64, number string) (int, error) {
	if !s.running() {
		return 0, errors.New("the phone listener isn't running, or is still starting")
	}
	var jobs []*sendJob
	left, err := s.notifyConfirmLocked(name, version, number, &jobs)
	s.joinCancelled(jobs, "a new subscription was confirmed")
	return left, err
}

// notifyConfirmLocked is notifyConfirm under nmu; a confirmation that
// replaces the active subscription puts the sends to the old one, which
// it cancelled, in jobs.
func (s *Server) notifyConfirmLocked(name string, version uint64, number string, jobs *[]*sendJob) (int, error) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if !s.nread || s.nbroken {
		return 0, errNotifyOff
	}
	p := s.nsubs[name]
	if p == nil || p.Pending == nil || !s.keeps(name, p.Session) {
		return 0, errNoPending
	}
	q := p.Pending
	if !s.now().Before(q.Expires) {
		s.discardPendingLocked(name)
		return 0, errExpired
	}
	if q.Tries >= control.PhoneTries {
		// Spent, but still on file (a stop after the last reservation, a
		// discard not written): refused before any comparison.
		if s.discardPendingLocked(name) {
			log.Printf("phone %s: the pending subscription's tries were spent; discarded", name)
		}
		return 0, control.ErrWrongNumber
	}
	if q.Version != version {
		return 0, errChanged
	}
	reserved := s.nsubs.clone()
	reserved[name].Pending.Tries++
	if s.saveSubsLocked(reserved) != nil {
		return 0, errNoTry
	}
	tries := reserved[name].Pending.Tries
	if !equalHex(numberHash(q.Salt, number), q.Number) {
		log.Printf("phone %s: a wrong notification number at the terminal (%d of %d)", name, tries, control.PhoneTries)
		if tries < control.PhoneTries {
			return control.PhoneTries - tries, control.ErrWrongNumber
		}
		if s.discardPendingLocked(name) {
			log.Printf("phone %s: three wrong numbers; the pending subscription is discarded", name)
		}
		return 0, control.ErrWrongNumber
	}
	next := s.nsubs.clone()
	np := next[name]
	a := np.Pending.sub
	a.Broken = false
	np.Active, np.Pending, np.Confirmed = &a, nil, s.now()
	if s.saveSubsLocked(next) != nil {
		return 0, errNoTry
	}
	s.cancelConfirmLocked(name)
	*jobs = s.cancelActiveLocked(name, nil)
	log.Printf("phone %s: the notification number was confirmed; its subscription is active", name)
	return 0, nil
}

// discardPendingLocked deletes name's pending subscription and cancels
// its send; false if the file couldn't be written (the send is cancelled
// either way, and a spent one is refused and discarded again later).
func (s *Server) discardPendingLocked(name string) bool {
	s.cancelConfirmLocked(name)
	next := s.nsubs.clone()
	next[name].Pending = nil
	return s.saveSubsLocked(next) == nil
}

// NotifyTest is phone-notify-test: one fixed-text notification to the
// phone's active subscription, now, with the outcome in fixed words.
// Never from a page: only the control socket asks for it.
func (s *Server) NotifyTest(name string) error {
	_, err := guarded(s, func() (struct{}, error) { return struct{}{}, s.notifyTest(name) })
	return err
}

// wakeSends is the wake's rule for notifications, as for pairing: every
// send in flight is cancelled (a TTL worked out before the suspend may
// have run out under it) and every pending subscription is discarded,
// its number with it; the phone turns notifications on again.
func (s *Server) wakeSends() int {
	s.at("wake-sends")
	n, jobs := s.wakeSendsLocked()
	s.joinCancelled(jobs, "a wake")
	return n
}

// wakeSendsLocked is wakeSends under nmu: the wake generation moves on, so
// nothing queued before it registers a send after it, and every send is
// cancelled and returned for joining.
func (s *Server) wakeSendsLocked() (int, []*sendJob) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if s.nclosed {
		// Close has begun: its own cancels and joins every send, and the
		// file may already be a successor's.
		return 0, nil
	}
	s.wakeGen.Add(1)
	var jobs []*sendJob
	for j := range s.nsends {
		j.cancel()
		jobs = append(jobs, j)
	}
	if !s.nread || s.nbroken {
		return 0, jobs
	}
	next := s.nsubs.clone()
	n := dropPendings(next)
	if n > 0 && s.saveSubsLocked(next) != nil {
		// The numbers die with the wake even unwritten: memory runs
		// ahead of the file until the next write carries it.
		s.nsubs = next
	}
	return n, jobs
}

func (s *Server) notifyTest(name string) error {
	if !s.running() {
		return errors.New("the phone listener isn't running, or is still starting")
	}
	s.nmu.Lock()
	key, snd, err := s.keyLocked()
	var a sub
	var j *sendJob
	p := s.nsubs[name]
	found := err == nil && p != nil && p.Active != nil && s.keeps(name, p.Session)
	if found && !p.Active.Broken {
		a = *p.Active
		j = s.newJobLocked(name, p.Session, a.Version, jobTest)
	}
	broken := found && p.Active.Broken
	s.nmu.Unlock()
	switch {
	case err != nil:
		return err
	case !found:
		return errors.New("this phone has no confirmed subscription: turn notifications on in the app and run pneu phone confirm")
	case broken:
		return errors.New("notifications on this phone are marked broken: turn them off and on again in the app")
	case j == nil:
		return errors.New("the phone listener is closing")
	}
	defer s.finishJob(j)
	sub, err := a.subscription()
	if err != nil {
		return errors.New("the stored subscription doesn't parse")
	}
	ctx, cancel := context.WithTimeout(j.ctx, s.ntestWait)
	defer cancel()
	msg := webpush.Message{Payload: testPayload(s.now()), Topic: testTopic(key)}
	build := func(context.Context) (webpush.Message, error) { return msg, nil }
	err = s.transmitBuilt(ctx, j, sub, snd, time.Time{}, build)
	if webpush.CodeOf(err) == webpush.CodeUnauthorized {
		err = s.transmitBuilt(ctx, j, sub, snd, time.Time{}, build) // once more, with a fresh token
	}
	var we *webpush.Error
	switch code := webpush.CodeOf(err); {
	case err == nil:
		log.Printf("phone %s: the push service accepted a test notification", name)
		return nil
	case errors.Is(err, errStale):
		return errors.New("the phone was removed or paired again, or its subscription changed, meanwhile; nothing sent")
	case errors.Is(err, errNodeDoubt):
		return errors.New("tailscale doesn't show this phone's node as paired and current (or didn't answer); nothing sent")
	case code == webpush.CodeGone:
		s.dropActive(j)
		return errors.New("the push service says this subscription is gone (404/410); it is deleted: turn notifications on again in the app")
	case code == webpush.CodeUnauthorized:
		s.markBroken(j)
		return errors.New("the push service refused pneu's VAPID key twice (401/403); notifications are marked broken")
	case code == webpush.CodeBadRequest:
		s.markBroken(j)
		return errors.New("the push service refused the request (400); notifications are marked broken")
	case (code == webpush.CodeRateLimited || code == webpush.CodeUnavailable) && errors.As(err, &we):
		return fmt.Errorf("the push service is busy (%s); try again in %v", code, max(we.After, time.Second).Round(time.Second))
	case code == webpush.CodeNetwork || code == webpush.CodeNotSent || code == webpush.CodeAddress:
		return fmt.Errorf("couldn't reach the push service (%s)", code)
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return errors.New("no answer from the push service in time")
	default:
		return fmt.Errorf("the push service refused it (%s)", code)
	}
}

// activeOf is j's active subscription in m, if it is still the one.
func activeOf(m subsMap, j *sendJob) *phoneSubs {
	p := m[j.name]
	if p == nil || p.Active == nil || p.Active.Version != j.version || !equalHex(p.Session, j.session) {
		return nil
	}
	return p
}

// dropActive deletes j's version, if it is still the active one of j's
// pairing.
func (s *Server) dropActive(j *sendJob) {
	s.joinCancelled(s.dropActiveLocked(j), "a subscription was deleted")
}

// dropActiveLocked deletes j's version and cancels the pairing's other
// sends to it. Only the send that deletes it joins them, so two sends
// that both hear 404 never wait on each other.
func (s *Server) dropActiveLocked(j *sendJob) []*sendJob {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if activeOf(s.nsubs, j) == nil {
		return nil
	}
	next := s.nsubs.clone()
	next[j.name].Active = nil
	if s.saveSubsLocked(next) != nil {
		return nil
	}
	log.Printf("phone %s: the push service says the active subscription is gone; deleted", j.name)
	return s.cancelActiveLocked(j.name, j)
}

// markBroken marks j's version broken, if it is still the active one of
// j's pairing, until the phone subscribes again.
func (s *Server) markBroken(j *sendJob) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if activeOf(s.nsubs, j) == nil {
		return
	}
	next := s.nsubs.clone()
	next[j.name].Active.Broken = true
	if s.saveSubsLocked(next) == nil {
		log.Printf("phone %s: notifications are marked broken", j.name)
	}
}
