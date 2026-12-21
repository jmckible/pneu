package phone

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"slices"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/jsonopt"
	"github.com/jmckible/pneu/internal/web"
)

// CodeTries is how many wrong codes end a pairing; control.PhoneTries how
// many wrong numbers.
const CodeTries = 5

// pairingVersion is the pairing file's format, its own: phones.json's
// Version may move without it.
const pairingVersion = 1

var randRead = func(b []byte) { rand.Read(b) }

func randHex(n int) string {
	b := make([]byte, n)
	randRead(b)
	return hex.EncodeToString(b)
}

// tries is one pairing's persisted count, keyed by its code's hash in the
// daemon's pairing file: tries at the code and at the number (each
// counted before it is judged), whether its code was used, whether it has
// ended, and whether a try is open (written as reserved, its outcome not
// yet written). A restart resets none of it, and a try left open ends
// the pairing.
type tries struct {
	Codes, Numbers    uint64
	Used, Ended, Open bool
}

// attempt is what a right code made, in memory only: the number the phone
// shows, the hash of the secret its Continue form carries, and the
// session token, which only the handoff's exchange hands over, once the
// terminal has confirmed the number (docs/phone.md, "As built: pairing by
// QR"). A restart loses it, and with it the pairing. It is forgotten once
// a request carries its session (SessionSeen): the pairing is done; and
// once nothing can use it any more (end), whether or not the icon ever
// came, so the raw session token is held no longer than its handoffs.
type attempt struct {
	code     string // the record's code hash
	number   string
	secret   string // SHA of the form's secret
	token    string
	made     time.Time
	confirm  bool
	handoffs []handoff // Continue's, oldest first, at most maxHandoffs
}

// handoff is one Continue's handoff: the hash of the token its cookie
// carries, and when it was made. It is good for HandoffTTL, and until the
// session it hands over is first seen.
type handoff struct {
	hash string
	made time.Time
}

// HandoffTTL is a handoff's life: its cookie's Max-Age (web.PhoneHandoffAge).
const HandoffTTL = 10 * time.Minute

// end is when nothing can use a any more: Continue stops at AttemptTTL
// from the code's entry, and each handoff at HandoffTTL from its
// Continue, so the later of those.
func (a *attempt) end() time.Time {
	t := a.made.Add(AttemptTTL)
	for _, h := range a.handoffs {
		if e := h.made.Add(HandoffTTL); e.After(t) {
			t = e
		}
	}
	return t
}

// lostPairing is a confirmed pairing a wake ended (V2): the session hash
// its record may yet be written paired with, and until when a reload that
// writes it is told so. That reload is pneu phone add's, which follows
// the confirmation at once (and slept through the wake with it), so
// AttemptTTL from the wake bounds it.
type lostPairing struct {
	session string
	until   time.Time
}

// forgetLocked drops, under pmu, every attempt past its end and every
// lost pairing past its time: the attempt's session token leaves memory,
// and the reload's interrupted stops naming the phone.
func (s *Server) forgetLocked() {
	now := s.now()
	for name, a := range s.attempts {
		if !now.Before(a.end()) {
			delete(s.attempts, name)
			log.Printf("phone %s: its pairing's time is up; the pairing is forgotten", name)
		}
	}
	for name, l := range s.lost {
		if !now.Before(l.until) {
			delete(s.lost, name)
		}
	}
}

// forgetPairings is forgetLocked from the sweep, so an attempt nobody
// asks about again still leaves memory at its end.
func (s *Server) forgetPairings() {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	s.forgetLocked()
}

// maxHandoffs bounds a pairing's handoffs: a double tap on Continue makes
// two, and whichever answer lands last is the cookie the browser keeps, so
// each stays good.
const maxHandoffs = 4

// loadTries reads the pairing file at start. A file that can't be read or
// parsed counts as none, so every pairing in progress is over (Start's
// apply ends each pairing record the file doesn't hold), and a try left
// open ends its pairing: its outcome was never written.
func (s *Server) loadTries() {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	defer func() { s.ledger = true }()
	s.tries = map[string]*tries{}
	b, err := readPrivate(s.store.path(PairingFile), MaxFile)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		s.tries, err = parseTries(b)
	}
	if err != nil {
		log.Printf("phone: pairing file: %v; every pairing in progress is over", err)
		s.tries = map[string]*tries{}
		return
	}
	for _, t := range s.tries {
		if t.Open {
			t.Ended, t.Open = true, false
		}
	}
}

// noteCodesLocked gives every pairing record in the live generation its
// counts, under pmu. One the daemon hasn't seen is new when a reload
// brings it (pneu phone add needs the daemon's ack), and over at start:
// its counts were lost, or never written. The file is written before a
// reload is acknowledged; a write that fails ends the new pairings.
func (s *Server) noteCodesLocked(starting bool) error {
	if !s.ledger {
		return errNoLedger // never: Start reads the ledger before any apply
	}
	var added []*tries
	for _, r := range s.livePairings() {
		if s.tries[r.Code] != nil {
			continue
		}
		t := &tries{Ended: starting}
		s.tries[r.Code] = t
		added = append(added, t)
		if starting {
			log.Printf("phone %s: no pairing counts for its code; that pairing is over (pneu phone remove, then add)", r.Name)
		}
	}
	if err := s.saveTriesLocked(); err != nil {
		for _, t := range added {
			t.Ended = true
		}
		return fmt.Errorf("phone: pairing file: %w", err)
	}
	return nil
}

// saveTriesLocked writes the counts of the live generation's pairings,
// under pmu. A pairing that left the generation leaves the file.
func (s *Server) saveTriesLocked() error {
	if s.ledgerOff || !s.ledger {
		return errNoLedger
	}
	live := map[string]bool{}
	for _, r := range s.livePairings() {
		live[r.Code] = true
	}
	w := map[string]map[string]any{}
	for code, t := range s.tries {
		if live[code] {
			w[code] = map[string]any{"codes": t.Codes, "numbers": t.Numbers, "used": t.Used, "ended": t.Ended, "open": t.Open}
		}
	}
	b, err := json.MarshalIndent(map[string]any{"version": pairingVersion, "pairings": w}, "", "  ")
	if err != nil {
		return err
	}
	if err := s.writeFile(s.store.path(PairingFile), append(b, '\n')); err != nil {
		return err
	}
	s.unwritten = false
	return nil
}

// errNoLedger: the pairing file isn't this process's to write (not read
// yet, or fenced by Close).
var errNoLedger = errors.New("the pairing file is closed to this process")

// livePairings is the live generation's pairing records.
func (s *Server) livePairings() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for _, r := range s.file.Phones {
		if r.State == Pairing {
			out = append(out, r)
		}
	}
	return out
}

// recordNamed is the live record named name, if any.
func (s *Server) recordNamed(name string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.file.Lookup(name); r != nil {
		return *r, true
	}
	return Record{}, false
}

// parseTries reads the pairing file: exactly its keys, each once, every
// count bounded.
func parseTries(b []byte) (map[string]*tries, error) {
	type triesIn struct {
		Codes   *uint64 `json:"codes"`
		Numbers *uint64 `json:"numbers"`
		Used    *bool   `json:"used"`
		Ended   *bool   `json:"ended"`
		Open    *bool   `json:"open"`
	}
	var w struct {
		Version  *uint64        `json:"version"`
		Pairings jsontext.Value `json:"pairings"`
	}
	if err := decode(b, &w); err != nil {
		return nil, err
	}
	if !present(w.Version, w.Pairings) {
		return nil, errors.New("fields missing")
	}
	if *w.Version != pairingVersion {
		return nil, errors.New("another version")
	}
	pairings, err := jsonopt.Object[triesIn](w.Pairings, 4*MaxPhones, jsonopt.Strict)
	if errors.Is(err, jsonopt.ErrOver) {
		return nil, errors.New("too many pairings")
	}
	if err != nil {
		return nil, errNotOurs
	}
	out := map[string]*tries{}
	for code, p := range pairings {
		if !ValidHash(code) {
			return nil, errors.New("bad code hash")
		}
		if !present(p.Used, p.Ended, p.Open) {
			return nil, errors.New("fields missing")
		}
		if err := atMost(CodeTries, p.Codes); err != nil {
			return nil, err
		}
		if err := atMost(control.PhoneTries, p.Numbers); err != nil {
			return nil, err
		}
		out[code] = &tries{*p.Codes, *p.Numbers, *p.Used, *p.Ended, *p.Open}
	}
	return out, nil
}

// pairingRecord is the live record id was admitted as, if it is
// still a pairing one.
func (s *Server) pairingRecord(id web.PhoneID) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.file.Lookup(id.Name)
	if r == nil || r.State != Pairing || r.Node != id.Node || r.Code != id.Pairing {
		return Record{}, false
	}
	return *r, true
}

// reserveLocked counts a try before it is judged: open, written. A write
// that fails ends the pairing (in memory; the file still holds it as it
// was, and the try is never judged).
func (s *Server) reserveLocked(name string, t *tries, count *uint64) bool {
	*count++
	t.Open = true
	if err := s.saveTriesLocked(); err != nil {
		t.Ended, t.Open = true, false
		log.Printf("phone %s: pairing file: %v; this pairing has ended", name, err)
		return false
	}
	return true
}

// settleLocked writes a judged try's outcome. A write that fails ends the
// pairing in memory, and the file's open try ends it at the next start.
func (s *Server) settleLocked(name string, t *tries) bool {
	t.Open = false
	if err := s.saveTriesLocked(); err != nil {
		t.Ended = true
		log.Printf("phone %s: pairing file: %v; this pairing has ended", name, err)
		return false
	}
	return true
}

// EnterCode is a code typed on the phone being paired (docs/phone.md,
// "Pairing", step 6). The try is written as reserved before the code is
// judged, and its outcome before it is answered.
func (s *Server) EnterCode(id web.PhoneID, typed string) web.PairEntry {
	if id.Paired {
		return web.PairEntry{Outcome: web.PairNotPairing}
	}
	s.pmu.Lock()
	defer s.pmu.Unlock()
	s.forgetLocked()
	rec, ok := s.pairingRecord(id)
	t := s.tries[rec.Code]
	switch {
	case !ok, t == nil, t.Ended:
		return web.PairEntry{Outcome: web.PairEnded}
	case t.Used:
		return web.PairEntry{Outcome: web.PairUsed}
	case !s.now().Before(rec.Expires):
		return web.PairEntry{Outcome: web.PairExpired}
	}
	if !s.reserveLocked(rec.Name, t, &t.Codes) {
		return web.PairEntry{Outcome: web.PairFailed}
	}
	code, wellFormed := NormalizeCode(typed)
	right := wellFormed && equalHex(CodeHash(rec.Name, rec.Node, code), rec.Code)
	if right {
		t.Used = true
	} else if t.Codes >= CodeTries {
		t.Ended = true
	}
	if !s.settleLocked(rec.Name, t) {
		return web.PairEntry{Outcome: web.PairFailed}
	}
	if !right {
		log.Printf("phone %s: a wrong pairing code (%d of %d)", rec.Name, t.Codes, CodeTries)
		if t.Ended {
			return web.PairEntry{Outcome: web.PairEnded}
		}
		return web.PairEntry{Outcome: web.PairWrong, Left: int(CodeTries - t.Codes)}
	}
	b := make([]byte, 4)
	randRead(b)
	number := fmt.Sprintf("%06d", (uint32(b[0])<<24|uint32(b[1])<<16|uint32(b[2])<<8|uint32(b[3]))%1000000)
	secret := randHex(32)
	s.attempts[rec.Name] = &attempt{code: rec.Code, number: number, secret: SHA(secret), token: randHex(32), made: s.now()}
	log.Printf("phone %s: the pairing code was entered; waiting for the number at the terminal", rec.Name)
	return web.PairEntry{Outcome: web.PairRight, Number: number, Attempt: secret}
}

// Confirm is phone-confirm: the number the terminal read off the phone.
// A right one answers the session's hash, which `pneu phone add` writes
// into the record; three wrong ones end the pairing. Each try is written
// as reserved before it is judged.
func (s *Server) Confirm(name, number string) (control.Confirmed, error) {
	return guarded(s, func() (control.Confirmed, error) { return s.confirm(name, number) })
}

func (s *Server) confirm(name, number string) (control.Confirmed, error) {
	if !s.running() {
		return control.Confirmed{}, errors.New("the phone listener isn't running, or is still starting")
	}
	s.pmu.Lock()
	defer s.pmu.Unlock()
	s.forgetLocked()
	a := s.attempts[name]
	if a == nil || !s.now().Before(a.made.Add(AttemptTTL)) {
		return control.Confirmed{}, errors.New("no code entered on the phone yet (or that was over ten minutes ago, or pneu restarted since)")
	}
	r, found := s.recordNamed(name)
	ok := found && r.State == Pairing && r.Code == a.code
	t := s.tries[a.code]
	if !ok || t == nil || t.Ended {
		delete(s.attempts, name)
		return control.Confirmed{}, errors.New("this pairing has ended")
	}
	if !s.reserveLocked(name, t, &t.Numbers) {
		delete(s.attempts, name)
		return control.Confirmed{}, errors.New("couldn't record the try; this pairing has ended")
	}
	right := equalHex(SHA(number), SHA(a.number))
	if !right && t.Numbers >= control.PhoneTries {
		t.Ended = true
	}
	if !s.settleLocked(name, t) {
		delete(s.attempts, name)
		return control.Confirmed{}, errors.New("couldn't record the try; this pairing has ended")
	}
	if !right {
		if t.Ended {
			delete(s.attempts, name)
		}
		log.Printf("phone %s: a wrong number at the terminal (%d of %d)", name, t.Numbers, control.PhoneTries)
		return control.Confirmed{Left: int(control.PhoneTries - t.Numbers)}, control.ErrWrongNumber
	}
	a.confirm = true
	log.Printf("phone %s: the number was confirmed at the terminal", name)
	return control.Confirmed{Session: SHA(a.token)}, nil
}

// Continue is the number page's button: a handoff, for the browser that
// holds the attempt's secret, once the record is paired with the
// session token's hash and the connection was admitted as that record.
// Never the session itself: only Handoff's exchange hands that over.
func (s *Server) Continue(id web.PhoneID, secret string) web.PairContinue {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	s.forgetLocked()
	a := s.attempts[id.Name]
	if a == nil || !equalHex(SHA(secret), a.secret) || !s.now().Before(a.made.Add(AttemptTTL)) {
		return web.PairContinue{Outcome: web.ContinueGone}
	}
	rec, found := s.recordNamed(id.Name)
	switch {
	case !found || rec.Node != id.Node:
		return web.PairContinue{Outcome: web.ContinueGone}
	case rec.State == Pairing && rec.Code == a.code && !id.Paired && id.Pairing == a.code:
		return web.PairContinue{Outcome: web.ContinueWaiting, Number: a.number}
	case rec.State == Paired && a.confirm && id.Paired && equalHex(rec.Session, SHA(a.token)) && equalHex(id.Session, rec.Session):
		token := randHex(32)
		a.handoffs = append(a.handoffs, handoff{hash: SHA(token), made: s.now()})
		if len(a.handoffs) > maxHandoffs {
			a.handoffs = a.handoffs[len(a.handoffs)-maxHandoffs:]
		}
		log.Printf("phone %s: paired; handing off to the Home Screen app", id.Name)
		return web.PairContinue{Outcome: web.ContinueSet, Handoff: token}
	}
	return web.PairContinue{Outcome: web.ContinueGone}
}

// Handoff checks a handoff cookie's token for id (docs/phone.md, "As
// built: pairing by QR"): HandoffLive while it is one of this pairing's,
// within its ten minutes, the record id was admitted as paired with the
// session it holds, and that session not yet seen; exchanged, the session
// token, as often as asked until then, so an answer lost on the way (the
// cookie never set) leaves the app a way in. Anything else, a spent,
// expired, unknown or another record's handoff, is HandoffGone.
func (s *Server) Handoff(id web.PhoneID, token string, exchange bool) web.PairHandoff {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	s.forgetLocked()
	a := s.attempts[id.Name]
	if a == nil || !a.confirm || !ValidHash(token) || !id.Paired {
		return web.PairHandoff{Outcome: web.HandoffGone}
	}
	rec, found := s.recordNamed(id.Name)
	session := SHA(a.token)
	if !found || rec.State != Paired || rec.Node != id.Node || !equalHex(rec.Session, session) || !equalHex(id.Session, session) {
		return web.PairHandoff{Outcome: web.HandoffGone}
	}
	h, now := SHA(token), s.now()
	live := false
	for _, m := range a.handoffs {
		if equalHex(m.hash, h) && now.Before(m.made.Add(HandoffTTL)) {
			live = true
		}
	}
	switch {
	case !live:
		return web.PairHandoff{Outcome: web.HandoffGone}
	case !exchange:
		return web.PairHandoff{Outcome: web.HandoffLive}
	}
	log.Printf("phone %s: the handoff gave the Home Screen app its session", id.Name)
	return web.PairHandoff{Outcome: web.HandoffSet, Token: a.token}
}

// SessionSeen is a request carrying id's session: if a pairing's attempt
// still holds that session, the app has it, so the pairing is done and its
// handoffs are spent. Cheap when there is none.
func (s *Server) SessionSeen(id web.PhoneID) {
	if !id.Paired {
		return
	}
	s.pmu.Lock()
	defer s.pmu.Unlock()
	if a := s.attempts[id.Name]; a != nil && a.confirm && equalHex(SHA(a.token), id.Session) {
		delete(s.attempts, id.Name)
		log.Printf("phone %s: its session is in use; the pairing is done", id.Name)
	}
}

// endPairings ends every pairing in progress (Woke): its counts marked
// ended and written, its attempt forgotten. It returns how many ended.
func (s *Server) endPairings() int {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	n := 0
	for _, r := range s.livePairings() {
		if t := s.tries[r.Code]; t != nil && !t.Ended {
			t.Ended = true
			n++
		}
	}
	until := s.now().Add(AttemptTTL)
	for name, a := range s.attempts {
		if a.confirm {
			// Its record may still be written paired with this session:
			// that reload says the pairing was interrupted (V2).
			s.lost[name] = lostPairing{session: SHA(a.token), until: until}
		}
	}
	clear(s.attempts)
	if n > 0 {
		if err := s.saveTriesLocked(); err != nil {
			// Ended in memory, and written again on the sweep (V3).
			s.unwritten = true
			log.Printf("phone: pairing file: %v; the pairings ended in memory, written again on the sweep", err)
		}
	}
	return n
}

// retryLedger writes counts a wake ended whose write failed (V3). Any
// other write of the file carries them too, since it writes them all.
func (s *Server) retryLedger() {
	s.pmu.Lock()
	defer s.pmu.Unlock()
	if !s.unwritten || s.ledgerOff {
		return
	}
	if err := s.saveTriesLocked(); err != nil {
		log.Printf("phone: pairing file: %v; ended pairings still unwritten", err)
	}
}

// interruptedLocked names the paired records whose confirmed token a wake
// dropped (V2), within AttemptTTL of the wake, sorted; under pmu and mu.
// Their Continue can't finish.
func (s *Server) interruptedLocked() []string {
	s.forgetLocked()
	var out []string
	for name, l := range s.lost {
		r := s.file.Lookup(name)
		switch {
		case r != nil && r.State == Paired && equalHex(r.Session, l.session):
			out = append(out, name)
		case r == nil || r.State == Paired:
			delete(s.lost, name) // removed, or paired anew
		}
	}
	slices.Sort(out)
	return out
}

// dropAttemptsLocked forgets attempts whose record left or changed other
// than by its pairing completing; under pmu and mu.
func (s *Server) dropAttemptsLocked() {
	for name, a := range s.attempts {
		r := s.file.Lookup(name)
		switch {
		case r == nil:
		case r.State == Pairing && r.Code == a.code:
			continue
		case r.State == Paired && a.confirm && equalHex(r.Session, SHA(a.token)):
			continue
		}
		delete(s.attempts, name)
	}
}
