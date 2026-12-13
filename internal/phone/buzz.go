package phone

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/web"
	"github.com/jmckible/pneu/internal/webpush"
)

// What buzzes (docs/phone.md "What buzzes", "As built: step 5b"): a
// notification for a message the attention pass saw arrive at now by
// rule on a verified sender (attention.Verdict.Buzzes, through
// Config.Mail at the moment of each transmission), and one for an
// account going into a state that stops its mail. Arrived and
// AccountStatus only queue: neither the attention pass nor a sync ever
// waits on a push. The dispatcher (buzzLoop) reserves each send in its
// ledger before the send starts, and each send is a sendJob like the
// confirmation's: registered, checked before every transmission, and
// cancelled and joined by a removal, a re-pairing, a wake and Close.

const (
	// BuzzTTL is a notification's life from its reservation: retries
	// stop and the push service drops it once it is over.
	BuzzTTL = time.Hour
	// MaxBuzzSends bounds the mail and account notifications in flight at
	// once, across phones; MaxBuzzQueue the arrivals waiting for the
	// dispatcher. Past either, the arrival is dropped (and logged as a
	// count), never queued for later: losing a buzz is accepted, a late
	// one isn't wanted.
	MaxBuzzSends = 8
	MaxBuzzQueue = 64
	// SickAfter is how long an account's syncs must have failed, every one
	// this listener saw since the first of the run, awake, before it
	// counts as failing; SickDailyCap bounds the transitions an account
	// notifies of in a UTC day; maxSickObs the observations of one account
	// waiting for the dispatcher (past it the oldest go).
	SickAfter    = 30 * time.Minute
	SickDailyCap = 3
	maxSickObs   = 8
	// mailReadWait bounds the at-send read of the message.
	mailReadWait = 10 * time.Second
)

// Sickness is an account's state as the account notifications see it.
type Sickness string

const (
	SickOK           Sickness = "ok"           // ready, its last sync succeeded
	SickReauth       Sickness = "reauth"       // Gmail refused its token: expired or revoked
	SickUnauthorized Sickness = "unauthorized" // its credentials are gone
	SickFailing      Sickness = "failing"      // every sync has failed for SickAfter
)

var sicknesses = []Sickness{SickOK, SickReauth, SickUnauthorized, SickFailing}

// sicknessOf is st as a Sickness, "" for nothing to say: an account
// whose mail never flowed (no completed first pull) stops nothing,
// failures for less than SickAfter since failing (the first failure of
// the run as this listener saw it, awake; zero: none seen) are no state
// yet, and ok needs a sync that succeeded in this process (gmi's status
// starts clean at every start, so an account sick before a restart would
// otherwise read ok until its first sync, and be a new transition after
// it).
func sicknessOf(st gmi.Status, now, failing time.Time) Sickness {
	switch {
	case !st.Pulled:
		return ""
	case st.State == gmi.StateReauth:
		return SickReauth
	case st.State == gmi.StateUnauthorized:
		return SickUnauthorized
	case st.Failures > 0:
		if !failing.IsZero() && now.Sub(failing) >= SickAfter {
			return SickFailing
		}
		return ""
	case st.State == gmi.StateReady && st.LastErr == nil && !st.LastSync.IsZero():
		return SickOK
	}
	return ""
}

// The reasons a mail notification's build sends nothing.
var (
	errNoBuzz    = errors.New("the message no longer buzzes")
	errMailRead  = errors.New("the message didn't read")
	errRecovered = errors.New("the account's state moved on")
	errTooLarge  = errors.New("the payload is past webpush.MaxPayload")
)

// arrival is a queued message; wake is the wake generation it was
// queued in: one from before a wake never registers a send after it.
type arrival struct {
	account, id string
	wake        uint64
}

// sickObs is one observation of an account's state, in the order they
// came: wake as an arrival's, gen the account's generation it made, and
// cur that generation as it moves on (read without a lock, so the
// dispatcher and a send can ask under nmu whether a later state came).
type sickObs struct {
	state Sickness
	wake  uint64
	gen   uint64
	cur   *atomic.Uint64
}

// current: no other state of the account observed since o.
func (o sickObs) current() bool { return o.cur.Load() == o.gen }

// Arrived queues account's messages that the attention pass just gave a
// first verdict that buzzes (attention.Options.OnBuzz). It never waits.
func (s *Server) Arrived(account string, ids []string) {
	defer s.contain("arrival")
	if s.mail == nil || !config.ValidName(account) {
		return
	}
	s.bmu.Lock()
	s.queueLocked(account, ids)
	s.bmu.Unlock()
	s.kickBuzz()
}

// queueLocked adds account's ids to the queue, counting past
// MaxBuzzQueue as dropped; bmu held.
func (s *Server) queueLocked(account string, ids []string) {
	for _, id := range ids {
		if len(s.bq) >= MaxBuzzQueue {
			s.bdrop++
			continue
		}
		s.bq = append(s.bq, arrival{account, id, s.wakeGen.Load()})
	}
}

// AccountStatus takes account's sync status after a run or a re-auth
// (gmi's OnSynced and OnAuth, and each minute) and queues what it says,
// in order (bounded by maxSickObs): a state other than the last observed
// moves the account's generation on, which stops any send for an earlier
// one. It never waits.
func (s *Server) AccountStatus(account string, st gmi.Status) {
	defer s.contain("account state")
	if !config.ValidName(account) {
		return
	}
	now := s.now()
	s.bmu.Lock()
	defer s.bmu.Unlock()
	if st.Failures > 0 {
		if s.bfail[account].IsZero() {
			s.bfail[account] = now
		}
	} else {
		delete(s.bfail, account)
	}
	k := sicknessOf(st, now, s.bfail[account])
	if k == "" {
		return
	}
	cur := s.sgen[account]
	if cur == nil {
		cur = new(atomic.Uint64)
		s.sgen[account] = cur
	}
	if k != s.blast[account] {
		s.blast[account] = k
		cur.Add(1)
	}
	// The same state again is queued too (unless it already waits): one
	// whose record couldn't be written is tried again; one on file is
	// nothing.
	q := s.bstates[account]
	if n := len(q); n > 0 && q[n-1].state == k {
		return
	}
	q = append(q, sickObs{k, s.wakeGen.Load(), cur.Load(), cur})
	if len(q) > maxSickObs {
		q = q[len(q)-maxSickObs:]
	}
	s.bstates[account] = q
	s.kickBuzz()
}

func (s *Server) kickBuzz() {
	select {
	case s.bkick <- struct{}{}:
	default:
	}
}

// buzzLoop is the dispatcher: it takes what Arrived and AccountStatus
// queued and starts the sends.
func (s *Server) buzzLoop() {
	for {
		select {
		case <-s.stop:
			return
		case <-s.bkick:
		}
		s.dispatch()
	}
}

func (s *Server) dispatch() {
	s.bmu.Lock()
	q, states, dropped := s.bq, s.bstates, s.bdrop
	s.bq, s.bstates, s.bdrop = nil, map[string][]sickObs{}, 0
	s.bbusy = true
	s.bmu.Unlock()
	defer func() {
		s.bmu.Lock()
		s.bbusy = false
		s.bmu.Unlock()
	}()
	if dropped > 0 {
		log.Printf("phone: %d mail notification(s) dropped: more than %d arrivals waiting", dropped, MaxBuzzQueue)
	}
	accounts := make([]string, 0, len(states))
	for a := range states {
		accounts = append(accounts, a)
	}
	slices.Sort(accounts)
	for _, a := range accounts {
		for _, o := range states[a] {
			s.sickTransition(a, o)
		}
	}
	for _, a := range q {
		s.startBuzz(a)
	}
}

// dropQueued forgets what waits for the dispatcher, and every failure
// run's start: a wake's. (What the dispatcher already took is stopped by
// the wake generation.)
func (s *Server) dropQueued() {
	s.bmu.Lock()
	defer s.bmu.Unlock()
	s.bq = nil
	s.bstates = map[string][]sickObs{}
	clear(s.bfail)
}

// busyLocked counts the mail and account sends in flight.
func (s *Server) busyLocked() int {
	n := 0
	for j := range s.nsends {
		if j.kind == jobMail || j.kind == jobSick {
			n++
		}
	}
	return n
}

// target is one active subscription a notification goes to.
type target struct {
	name, session string
	version       uint64
	sub           webpush.Subscription
}

// targetsLocked is every paired phone's active subscription, by name,
// that isn't broken: never a pending one.
func (s *Server) targetsLocked() []target {
	names := make([]string, 0, len(s.nsubs))
	for n := range s.nsubs {
		names = append(names, n)
	}
	slices.Sort(names)
	var out []target
	for _, n := range names {
		p := s.nsubs[n]
		if p.Active == nil || p.Active.Broken || !s.keeps(n, p.Session) {
			continue
		}
		sub, err := p.Active.subscription()
		if err != nil {
			continue
		}
		out = append(out, target{n, p.Session, p.Active.Version, sub})
	}
	return out
}

// ---- mail ------------------------------------------------------------------

// startBuzz reserves the arrival's notification for each phone's active
// subscription that hasn't had it, in buzzed.json, and only once that is
// written starts the sends.
func (s *Server) startBuzz(a arrival) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if s.nclosed || !s.nread || s.nbroken || !s.bread || a.wake != s.wakeGen.Load() {
		return
	}
	key, snd, err := s.keyLocked()
	if err != nil {
		return
	}
	now := s.now()
	h := msgHash(a.account, a.id)
	next := slices.DeleteFunc(slices.Clone(s.bled), func(e buzzEntry) bool { return now.Sub(e.At) > BuzzKeep })
	var sends []target
	for _, t := range s.targetsLocked() {
		e := buzzEntry{Phone: t.name, Session: t.session, Version: t.version, Account: a.account, Message: h, At: now, Out: OutReserved}
		switch {
		case slices.ContainsFunc(next, e.same):
			continue // at most once a device, ever
		case s.busyLocked()+len(sends) >= MaxBuzzSends:
			log.Printf("phone %s: a mail notification for %s dropped: %d sends already in flight", t.name, a.account, MaxBuzzSends)
			continue
		case len(next) >= MaxBuzzed:
			log.Printf("phone %s: a mail notification for %s dropped: %s is full", t.name, a.account, BuzzedFile)
			continue
		}
		next = append(next, e)
		sends = append(sends, t)
	}
	if len(sends) == 0 {
		return
	}
	if s.saveBuzzedLocked(next) != nil {
		return // not reserved, not sent
	}
	for _, t := range sends {
		j := s.newJobLocked(t.name, t.session, t.version, jobMail)
		if j == nil {
			return
		}
		j.account, j.msg, j.key = a.account, a.id, key
		go func() {
			defer s.finishJob(j)
			defer s.contain("mail notification")
			out, why := s.deliver(j, t.sub, snd, now.Add(BuzzTTL), s.mailBuild(j))
			s.settleBuzz(j, out, why)
		}()
	}
}

// mailBuild reads, at each transmission, whether the message still
// buzzes and what its notification says.
func (s *Server) mailBuild(j *sendJob) func(context.Context) (webpush.Message, error) {
	return func(ctx context.Context) (webpush.Message, error) {
		c, cancel := context.WithTimeout(ctx, mailReadWait)
		b, err := s.mail(c, j.account, j.msg)
		cancel()
		switch {
		case errors.Is(err, web.ErrNoBuzz):
			return webpush.Message{}, errNoBuzz
		case err != nil:
			return webpush.Message{}, errMailRead
		}
		p, err := mailPayload(j.account, j.msg, b)
		if err != nil {
			return webpush.Message{}, err
		}
		m := webpush.Message{Payload: p}
		if b.Thread != "" {
			m.Topic = j.key.Topic(j.account, b.Thread)
		}
		return m, nil
	}
}

// mailTag is a message's notification tag: the same for every
// transmission of its notification, so a retry that delivers twice
// replaces the first without a second alert; another message's is
// another, so it alerts.
func mailTag(account, id string) string {
	sum := sha256.Sum256([]byte("pneu tag\x00" + account + "\x00" + id))
	return "m-" + hex.EncodeToString(sum[:16])
}

// mailPayload is a mail notification as the worker reads it: the
// sender's name, the subject, the thread's path, the badge.
func mailPayload(account, id string, b web.Buzz) ([]byte, error) {
	p := payload{V: 1, Title: b.Sender, Body: b.Subject, Tag: mailTag(account, id), Path: b.Path}
	if b.Badge >= 0 {
		n := b.Badge
		p.Badge = &n
	}
	out, err := json.Marshal(p)
	if err != nil || len(out) > webpush.MaxPayload {
		return nil, errTooLarge
	}
	return out, nil
}

// settleBuzz records a mail notification's outcome on its reservation,
// if it is still reserved; a write that fails leaves it reserved (may
// have been sent), which is never sent again either.
func (s *Server) settleBuzz(j *sendJob, out, why string) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if s.nclosed {
		return
	}
	e := buzzEntry{Phone: j.name, Session: j.session, Version: j.version, Account: j.account, Message: msgHash(j.account, j.msg)}
	i := slices.IndexFunc(s.bled, e.same)
	if i < 0 || s.bled[i].Out != OutReserved {
		return
	}
	next := slices.Clone(s.bled)
	next[i].Out = out
	if s.saveBuzzedLocked(next) != nil {
		return
	}
	if out == OutAccepted {
		log.Printf("phone %s: the push service accepted a mail notification for %s", j.name, j.account)
	} else {
		log.Printf("phone %s: a mail notification for %s: %s (%s)", j.name, j.account, out, why)
	}
}

// ---- an account going sick ---------------------------------------------------

// sickTransition records account's state if it is a transition from the
// last one sick.json holds, and for a transition into a state that stops
// mail reserves a notification for each phone's active subscription,
// then sends them. Back to ok is recorded, so the next sickness is a
// transition again, and sends nothing.
func (s *Server) sickTransition(account string, o sickObs) {
	st := o.state
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if s.nclosed || !s.sread || o.wake != s.wakeGen.Load() {
		return
	}
	// A state the account has already left is recorded, so what follows
	// it is judged against it, and notifies no one.
	current := o.current()
	now := s.now()
	last := s.sled[account]
	if st == SickOK {
		if last == nil || last.State == SickOK {
			return
		}
		next := s.sled.clone()
		e := last.clone()
		e.State, e.Since, e.Sends = SickOK, now, nil
		next[account] = e
		if s.saveSickLocked(next) == nil {
			log.Printf("phone: account %s is syncing again", account)
		}
		return
	}
	if last != nil && last.State == st {
		return
	}
	if last == nil && len(s.sled) >= MaxSickAccounts {
		log.Printf("phone: account %s is %s; not recorded or notified: %s holds %d accounts already", account, st, SickFile, MaxSickAccounts)
		return
	}
	// The cap's day is a high-water mark, as a subscription's is: a clock
	// stepped back keeps the day it already counted (bounded to a day
	// ahead, so a clock once far ahead doesn't hold it for good).
	day := now.UTC().Format(time.DateOnly)
	e := &sickEntry{Account: account, State: st, Since: now}
	if last != nil && last.Day >= day && last.Day <= now.UTC().AddDate(0, 0, 1).Format(time.DateOnly) {
		e.Day, e.Count = last.Day, last.Count
		day = last.Day
	}
	var key *webpush.Key
	var snd Sender
	var sends []target
	if current && e.Count < SickDailyCap && s.nread && !s.nbroken {
		var err error
		if key, snd, err = s.keyLocked(); err == nil {
			for _, t := range s.targetsLocked() {
				if s.busyLocked()+len(sends) >= MaxBuzzSends {
					log.Printf("phone %s: account %s's notification dropped: %d sends already in flight", t.name, account, MaxBuzzSends)
					continue
				}
				e.Sends = append(e.Sends, sickSend{Phone: t.name, Session: t.session, Version: t.version, At: now, Out: OutReserved})
				sends = append(sends, t)
			}
		}
	}
	if len(sends) > 0 {
		e.Day, e.Count = day, e.Count+1
	}
	next := s.sled.clone()
	next[account] = e
	if s.saveSickLocked(next) != nil {
		return // not recorded: the next status tries the transition again
	}
	switch {
	case e.Count >= SickDailyCap && len(sends) == 0:
		log.Printf("phone: account %s is %s; no notification, %d already today", account, st, SickDailyCap)
	default:
		log.Printf("phone: account %s is %s; notifying %d phone(s)", account, st, len(sends))
	}
	for _, t := range sends {
		j := s.newJobLocked(t.name, t.session, t.version, jobSick)
		if j == nil {
			return
		}
		j.account, j.state, j.since, j.key, j.obs = account, st, now, key, o
		go func() {
			defer s.finishJob(j)
			defer s.contain("account notification")
			out, why := s.deliver(j, t.sub, snd, now.Add(BuzzTTL), s.sickBuild(j))
			s.settleSick(j, out, why)
		}()
	}
}

// sickEntryLocked is j's transition in sick.json if it is still the last.
func (s *Server) sickEntryLocked(j *sendJob) *sickEntry {
	e := s.sled[j.account]
	if e == nil || e.State != j.state || !e.Since.Equal(j.since) {
		return nil
	}
	return e
}

// sickBuild checks, at each transmission, that the transition is still
// the account's last (it hasn't recovered meanwhile).
func (s *Server) sickBuild(j *sendJob) func(context.Context) (webpush.Message, error) {
	return func(context.Context) (webpush.Message, error) {
		s.nmu.Lock()
		current := s.sickEntryLocked(j) != nil
		s.nmu.Unlock()
		if !current || !j.obs.current() {
			return webpush.Message{}, errRecovered
		}
		return webpush.Message{Payload: sickPayload(j.account, j.state), Topic: j.key.Topic(j.account, "")}, nil
	}
}

// sickPayload carries the account's name and fixed words for its state,
// nothing else; its tag is the account's, so a later one replaces it.
func sickPayload(account string, st Sickness) []byte {
	var body string
	switch st {
	case SickReauth:
		body = "Mail for " + account + " has stopped: Gmail refused its access, which has expired or been revoked. Run pneu account auth " + account + " at the server."
	case SickUnauthorized:
		body = "Mail for " + account + " has stopped: its Gmail credentials are gone. Run pneu account auth " + account + " at the server."
	default:
		body = "Mail for " + account + " hasn't synced for half an hour. pneu at the server says why."
	}
	sum := sha256.Sum256([]byte("pneu sick\x00" + account))
	b, _ := json.Marshal(payload{V: 1, Title: "pneu", Body: body, Tag: "s-" + hex.EncodeToString(sum[:16]), Path: "/"})
	return b
}

// settleSick records an account notification's outcome on its send, if
// the transition is still the last and the send still reserved.
func (s *Server) settleSick(j *sendJob, out, why string) {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	if s.nclosed || s.sickEntryLocked(j) == nil {
		return
	}
	next := s.sled.clone()
	e := next[j.account]
	i := slices.IndexFunc(e.Sends, func(x sickSend) bool {
		return x.Phone == j.name && equalHex(x.Session, j.session) && x.Version == j.version
	})
	if i < 0 || e.Sends[i].Out != OutReserved {
		return
	}
	e.Sends[i].Out = out
	if s.saveSickLocked(next) != nil {
		return
	}
	if out == OutAccepted {
		log.Printf("phone %s: the push service accepted account %s's notification", j.name, j.account)
	} else {
		log.Printf("phone %s: account %s's notification: %s (%s)", j.name, j.account, out, why)
	}
}

// ---- sending -----------------------------------------------------------------

// deliver sends one notification to j's active subscription by docs/phone.md
// "Sending (P11)" until the push service accepts it, refuses it for good,
// or expires passes, building it afresh at each transmission. It returns
// the ledger's outcome and, for the log, a fixed reason.
func (s *Server) deliver(j *sendJob, sub webpush.Subscription, snd Sender, expires time.Time, build func(context.Context) (webpush.Message, error)) (string, string) {
	unauthorized := 0
	backoff := s.nbackoff
	tried := false // a transmission may have reached the push service
	unsent := func(why string) (string, string) {
		if tried {
			return OutUnknown, why
		}
		return OutUnsent, why
	}
	for {
		if j.ctx.Err() != nil {
			return unsent("cancelled")
		}
		err := s.transmitBuilt(j.ctx, j, sub, snd, expires, build)
		wait := backoff
		code := webpush.CodeOf(err)
		switch {
		case err == nil:
			return OutAccepted, ""
		case errors.Is(err, errStale):
			return unsent("its phone or subscription changed")
		case errors.Is(err, errNoBuzz):
			return unsent("the message no longer buzzes")
		case errors.Is(err, errMailRead):
			return unsent("the message didn't read")
		case errors.Is(err, errRecovered):
			return unsent("the account recovered first")
		case errors.Is(err, errTooLarge):
			return unsent("its payload was too large, a bug")
		case errors.Is(err, errLate):
			return unsent("its hour ran out")
		case j.ctx.Err() != nil:
			tried = tried || code == webpush.CodeNetwork || code == webpush.CodeUnknown
			return unsent("cancelled")
		case errors.Is(err, errNodeDoubt):
			// No send while the phone's node is in doubt; try again.
		case code == webpush.CodeGone:
			s.dropActive(j)
			return OutRefused, "the subscription is gone (404/410)"
		case code == webpush.CodeUnauthorized:
			unauthorized++
			if unauthorized < 2 {
				continue // a fresh token: Send makes one every time
			}
			s.markBroken(j)
			return OutRefused, "pneu's key refused twice (401/403)"
		case code == webpush.CodeBadRequest:
			s.markBroken(j)
			return OutRefused, "refused as malformed (400)"
		case code == webpush.CodeTooLarge:
			return OutRefused, "refused as too large (413), a bug"
		case code == webpush.CodeNetwork:
			// The request began to go out and no answer came: the push
			// service may have it. Another try could show it twice.
			return OutUnknown, "no answer after it went out"
		case code == webpush.CodeRateLimited || code == webpush.CodeUnavailable || code == webpush.CodeNotSent || code == webpush.CodeAddress:
			// Answered without accepting it, or provably never sent.
			var we *webpush.Error
			if errors.As(err, &we) && we.After > wait {
				wait = we.After
			}
		case code == webpush.CodeMessage || code == webpush.CodeSubscription:
			return unsent("webpush refused it before sending (" + string(code) + ")")
		case code == webpush.CodeUnknown:
			return OutUnknown, "an answer other than 201"
		default:
			return OutRefused, "refused (" + string(code) + ")"
		}
		if s.now().Add(wait + time.Second).After(expires) {
			return unsent("its hour ran out")
		}
		select {
		case <-j.ctx.Done():
			return unsent("cancelled")
		case <-time.After(wait):
		}
		backoff = min(backoff*2, s.nbackoffMax)
	}
}
