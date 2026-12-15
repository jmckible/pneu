package phone

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"slices"
	"time"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/strictjson"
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
// session token Continue sets once the terminal has confirmed the number.
// A restart loses it, and with it the pairing.
type attempt struct {
	code    string // the record's code hash
	number  string
	secret  string // SHA of the form's secret
	token   string
	made    time.Time
	confirm bool
}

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

// parseTries reads the pairing file by token.
func parseTries(b []byte) (map[string]*tries, error) {
	out := map[string]*tries{}
	var version uint64
	seen := map[string]bool{}
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		seen[key] = true
		switch key {
		case "version":
			var err error
			version, err = strictjson.Uint(dec, 1000)
			return err
		case "pairings":
			return strictjson.Object(dec, func(code string) error {
				if !ValidHash(code) || out[code] != nil {
					return errors.New("bad code hash")
				}
				if len(out) >= 4*MaxPhones {
					return errors.New("too many pairings")
				}
				t := &tries{}
				n := 0
				err := strictjson.Object(dec, func(k string) error {
					n++
					var err error
					switch k {
					case "codes":
						t.Codes, err = strictjson.Uint(dec, CodeTries)
					case "numbers":
						t.Numbers, err = strictjson.Uint(dec, control.PhoneTries)
					case "used":
						t.Used, err = strictjson.Bool(dec)
					case "ended":
						t.Ended, err = strictjson.Bool(dec)
					case "open":
						t.Open, err = strictjson.Bool(dec)
					default:
						return strictjson.ErrUnknown
					}
					return err
				})
				if err == nil && n != 5 {
					err = errors.New("fields missing")
				}
				out[code] = t
				return err
			})
		}
		return strictjson.ErrUnknown
	})
	if err != nil {
		return nil, err
	}
	if !seen["version"] || !seen["pairings"] || version != pairingVersion {
		return nil, fmt.Errorf("version %d, want %d", version, pairingVersion)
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

// Continue is the number page's button: the token, for the browser that
// holds the attempt's secret, once the record is paired with that
// token's hash and the connection was admitted as that record.
func (s *Server) Continue(id web.PhoneID, secret string) web.PairContinue {
	s.pmu.Lock()
	defer s.pmu.Unlock()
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
		log.Printf("phone %s: paired; session set", id.Name)
		return web.PairContinue{Outcome: web.ContinueSet, Token: a.token}
	}
	return web.PairContinue{Outcome: web.ContinueGone}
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
	for name, a := range s.attempts {
		if a.confirm {
			// Its record may still be written paired with this session:
			// that reload says the pairing was interrupted (V2).
			s.lost[name] = SHA(a.token)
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
// dropped (V2), sorted; under pmu and mu. Their Continue can't finish.
func (s *Server) interruptedLocked() []string {
	var out []string
	for name, h := range s.lost {
		r := s.file.Lookup(name)
		switch {
		case r != nil && r.State == Paired && equalHex(r.Session, h):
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
