package phone

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"slices"
	"time"

	"github.com/jmckible/pneu/internal/config"
	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/strictjson"
)

// The ledgers (docs/phone.md "What buzzes", "As built: step 5b"): what
// has been sent, each entry written as reserved before its send, so a
// restart or a retry never sends twice. The daemon's own files, with
// subs.json's rules (0600 in the 0700 phone directory, O_NOFOLLOW,
// parsed by token, temp + fsync + rename + fsync dir, written only
// under nmu). A file that doesn't read leaves that kind of notification
// off until a restart reads it, and is never written over. The digest's
// ledger, step 6, will be a third file beside them.

const (
	// BuzzedFile holds mail notifications by (pairing, subscription
	// version, account, message): a message buzzes a device at most once.
	// An entry is kept BuzzKeep from its reservation: a message arrives
	// only within attention's ArrivalWindow of Gmail's receipt and only at
	// its first verdict, so a week is far past any second chance (a
	// clock stepped back further than that is the limit). MaxBuzzed
	// entries at most: a reservation past it is refused, never another
	// entry dropped for it.
	BuzzedFile    = "buzzed.json"
	MaxBuzzed     = 4096
	MaxBuzzedFile = 2 << 20
	BuzzKeep      = 7 * 24 * time.Hour

	// SickFile holds, per account, the last transition seen (state and
	// since) and the sends made for it: one notification per transition
	// into a state that stops mail. Only the last is kept, so it is as
	// long as the configured accounts (MaxSickAccounts).
	SickFile        = "sick.json"
	MaxSickAccounts = 64
	MaxSickFile     = 256 << 10

	ledgerVersion = 1
)

// A send's outcome, as the ledgers record it. Only accepted says the
// push service took it (never that it was delivered); reserved, with no
// outcome written, says it may have been sent. Nothing in a ledger is
// ever sent again, whatever its outcome.
const (
	OutReserved = "reserved"
	OutAccepted = "accepted"
	OutRefused  = "refused" // the push service refused it, for good
	OutUnsent   = "unsent"  // nothing was transmitted
	OutUnknown  = "unknown" // transmitted, and no answer says what became of it
)

var outcomes = []string{OutReserved, OutAccepted, OutRefused, OutUnsent, OutUnknown}

// buzzEntry is one mail notification to one subscription version.
// Message is msgHash's, never the Message-ID.
type buzzEntry struct {
	Phone, Session string
	Version        uint64
	Account        string
	Message        string
	At             time.Time
	Out            string
}

func (e buzzEntry) same(f buzzEntry) bool {
	return e.Phone == f.Phone && equalHex(e.Session, f.Session) && e.Version == f.Version && e.Account == f.Account && e.Message == f.Message
}

// msgHash is a message's name in the ledger.
func msgHash(account, id string) string {
	sum := sha256.Sum256([]byte("pneu buzzed\x00" + account + "\x00" + id))
	return hex.EncodeToString(sum[:])
}

type wireBuzz struct {
	Phone   string `json:"phone"`
	Session string `json:"session"`
	Version uint64 `json:"version"`
	Account string `json:"account"`
	Message string `json:"message"`
	At      string `json:"at"`
	Out     string `json:"out"`
}

func encodeBuzzed(es []buzzEntry) ([]byte, error) {
	w := struct {
		Version int        `json:"version"`
		Entries []wireBuzz `json:"entries"`
	}{ledgerVersion, []wireBuzz{}}
	for _, e := range es {
		w.Entries = append(w.Entries, wireBuzz{e.Phone, e.Session, e.Version, e.Account, e.Message, formatTime(e.At), e.Out})
	}
	return encodeLedger(w, MaxBuzzedFile)
}

func encodeLedger(w any, max int) ([]byte, error) {
	b, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(b)+1 > max {
		return nil, fmt.Errorf("%d bytes, past the %d the daemon reads", len(b)+1, max)
	}
	return append(b, '\n'), nil
}

// parseBuzzed reads buzzed.json by token: the known keys, each once,
// every field bounded and valid, no entry twice, at most MaxBuzzed.
func parseBuzzed(b []byte) ([]buzzEntry, error) {
	var es []buzzEntry
	version, err := parseLedger(b, "entries", MaxBuzzed, func(dec *json.Decoder) error {
		var e buzzEntry
		var at string
		err := fieldsOnce(dec, map[string]func() error{
			"phone":   func() (err error) { e.Phone, err = strictjson.String(dec, 64); return },
			"session": func() (err error) { e.Session, err = strictjson.String(dec, 64); return },
			"version": func() (err error) { e.Version, err = strictjson.Uint(dec, maxGen); return },
			"account": func() (err error) { e.Account, err = strictjson.String(dec, 64); return },
			"message": func() (err error) { e.Message, err = strictjson.String(dec, 64); return },
			"at":      func() (err error) { at, err = strictjson.String(dec, 64); return },
			"out":     func() (err error) { e.Out, err = strictjson.String(dec, 16); return },
		})
		if err != nil {
			return err
		}
		if e.At, err = parseTime(at); err != nil {
			return err
		}
		if !control.ValidPhoneName(e.Phone) || !ValidHash(e.Session) || e.Version == 0 || !config.ValidName(e.Account) ||
			!ValidHash(e.Message) || !slices.Contains(outcomes, e.Out) {
			return errors.New("bad entry")
		}
		if slices.ContainsFunc(es, e.same) {
			return errors.New("an entry twice")
		}
		es = append(es, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if version != ledgerVersion {
		return nil, fmt.Errorf("version %d, want %d", version, ledgerVersion)
	}
	return es, nil
}

// parseLedger reads a ledger's two keys, version and the named list,
// each exactly once.
func parseLedger(b []byte, list string, max int, elem func(dec *json.Decoder) error) (uint64, error) {
	var version uint64
	seen := map[string]bool{}
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		if seen[key] {
			return fmt.Errorf("%q twice", key)
		}
		seen[key] = true
		switch key {
		case "version":
			var err error
			version, err = strictjson.Uint(dec, 1000)
			return err
		case list:
			return strictjson.Array(dec, max, func(int) error { return elem(dec) })
		}
		return strictjson.ErrUnknown
	})
	if err != nil {
		return 0, err
	}
	if !seen["version"] || !seen[list] {
		return 0, errors.New("fields missing")
	}
	return version, nil
}

// fieldsOnce reads one object whose keys are exactly those of read, each
// once.
func fieldsOnce(dec *json.Decoder, read map[string]func() error) error {
	seen := map[string]bool{}
	err := strictjson.Object(dec, func(key string) error {
		f := read[key]
		if f == nil {
			return strictjson.ErrUnknown
		}
		if seen[key] {
			return fmt.Errorf("%q twice", key)
		}
		seen[key] = true
		return f()
	})
	if err != nil {
		return err
	}
	if len(seen) != len(read) {
		return errors.New("fields missing")
	}
	return nil
}

// sickSend is one sickness notification to one subscription version.
type sickSend struct {
	Phone, Session string
	Version        uint64
	At             time.Time
	Out            string
}

// sickEntry is an account's last transition: the state it went into and
// when this process saw it, the sends made for it, and how many
// transitions sent on Day (UTC; SickDailyCap).
type sickEntry struct {
	Account string
	State   Sickness
	Since   time.Time
	Day     string
	Count   int
	Sends   []sickSend
}

func (e *sickEntry) clone() *sickEntry {
	c := *e
	c.Sends = slices.Clone(e.Sends)
	return &c
}

// sickLedger is every account's last transition, by account.
type sickLedger map[string]*sickEntry

func (l sickLedger) clone() sickLedger {
	c := sickLedger{}
	for k, v := range l {
		c[k] = v.clone()
	}
	return c
}

type wireSickSend struct {
	Phone   string `json:"phone"`
	Session string `json:"session"`
	Version uint64 `json:"version"`
	At      string `json:"at"`
	Out     string `json:"out"`
}

type wireSick struct {
	Account string         `json:"account"`
	State   string         `json:"state"`
	Since   string         `json:"since"`
	Day     string         `json:"day"`
	Count   int            `json:"count"`
	Sends   []wireSickSend `json:"sends"`
}

func encodeSick(l sickLedger) ([]byte, error) {
	w := struct {
		Version  int        `json:"version"`
		Accounts []wireSick `json:"accounts"`
	}{ledgerVersion, []wireSick{}}
	names := make([]string, 0, len(l))
	for n := range l {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		e := l[n]
		ws := wireSick{Account: e.Account, State: string(e.State), Since: formatTime(e.Since), Day: e.Day, Count: e.Count, Sends: []wireSickSend{}}
		for _, s := range e.Sends {
			ws.Sends = append(ws.Sends, wireSickSend{s.Phone, s.Session, s.Version, formatTime(s.At), s.Out})
		}
		w.Accounts = append(w.Accounts, ws)
	}
	return encodeLedger(w, MaxSickFile)
}

func parseSick(b []byte) (sickLedger, error) {
	l := sickLedger{}
	version, err := parseLedger(b, "accounts", MaxSickAccounts, func(dec *json.Decoder) error {
		e := &sickEntry{}
		var state, since string
		var count uint64
		err := fieldsOnce(dec, map[string]func() error{
			"account": func() (err error) { e.Account, err = strictjson.String(dec, 64); return },
			"state":   func() (err error) { state, err = strictjson.String(dec, 16); return },
			"since":   func() (err error) { since, err = strictjson.String(dec, 64); return },
			"day":     func() (err error) { e.Day, err = strictjson.String(dec, 10); return },
			"count":   func() (err error) { count, err = strictjson.Uint(dec, SickDailyCap); e.Count = int(count); return },
			"sends": func() error {
				return strictjson.Array(dec, MaxPhones, func(int) error {
					var s sickSend
					var at string
					err := fieldsOnce(dec, map[string]func() error{
						"phone":   func() (err error) { s.Phone, err = strictjson.String(dec, 64); return },
						"session": func() (err error) { s.Session, err = strictjson.String(dec, 64); return },
						"version": func() (err error) { s.Version, err = strictjson.Uint(dec, maxGen); return },
						"at":      func() (err error) { at, err = strictjson.String(dec, 64); return },
						"out":     func() (err error) { s.Out, err = strictjson.String(dec, 16); return },
					})
					if err != nil {
						return err
					}
					if s.At, err = parseTime(at); err != nil {
						return err
					}
					if !control.ValidPhoneName(s.Phone) || !ValidHash(s.Session) || s.Version == 0 || !slices.Contains(outcomes, s.Out) {
						return errors.New("bad send")
					}
					if slices.ContainsFunc(e.Sends, func(t sickSend) bool { return t.Phone == s.Phone }) {
						return errors.New("a phone twice")
					}
					e.Sends = append(e.Sends, s)
					return nil
				})
			},
		})
		if err != nil {
			return err
		}
		e.State = Sickness(state)
		if e.Since, err = parseTime(since); err != nil {
			return err
		}
		if !config.ValidName(e.Account) || !slices.Contains(sicknesses, e.State) {
			return errors.New("bad account or state")
		}
		if e.Day != "" {
			if d, err := time.Parse(time.DateOnly, e.Day); err != nil || d.Format(time.DateOnly) != e.Day {
				return errors.New("bad day")
			}
		}
		if (e.Day == "") != (e.Count == 0) || (e.State == SickOK && len(e.Sends) > 0) {
			return errors.New("bad count or sends")
		}
		if l[e.Account] != nil {
			return fmt.Errorf("account %s twice", e.Account)
		}
		l[e.Account] = e
		return nil
	})
	if err != nil {
		return nil, err
	}
	if version != ledgerVersion {
		return nil, fmt.Errorf("version %d, want %d", version, ledgerVersion)
	}
	return l, nil
}

// loadLedgers reads both ledgers at Start: one that isn't there is
// empty; one that doesn't read leaves its kind off until a restart.
func (s *Server) loadLedgers() {
	s.nmu.Lock()
	defer s.nmu.Unlock()
	b, err := readPrivate(s.store.path(BuzzedFile), MaxBuzzedFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.bread = true
	case err == nil:
		if s.bled, err = parseBuzzed(b); err == nil {
			s.bread = true
			break
		}
		fallthrough
	default:
		log.Printf("phone: %s doesn't read; mail notifications are off until pneu restarts with it fixed or removed", BuzzedFile)
	}
	b, err = readPrivate(s.store.path(SickFile), MaxSickFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.sled, s.sread = sickLedger{}, true
	case err == nil:
		if s.sled, err = parseSick(b); err == nil {
			s.sread = true
			break
		}
		fallthrough
	default:
		log.Printf("phone: %s doesn't read; account notifications are off until pneu restarts with it fixed or removed", SickFile)
	}
	s.retireSickLocked()
}

// retireSickLocked drops sick.json's entries for accounts no longer
// configured, so retired names never hold its MaxSickAccounts places. A
// write that fails leaves them, in memory too, until the next start.
func (s *Server) retireSickLocked() {
	if !s.sread || s.accounts == nil {
		return
	}
	next := s.sled.clone()
	var gone []string
	for a := range next {
		if !slices.Contains(s.accounts, a) {
			delete(next, a)
			gone = append(gone, a)
		}
	}
	if len(gone) > 0 && s.saveSickLocked(next) == nil {
		log.Printf("phone: %s: %d account(s) no longer configured dropped", SickFile, len(gone))
	}
}

// saveBuzzedLocked writes es and makes it the ledger; on failure nothing
// changes. Never once Close has begun, never over a file that didn't read.
func (s *Server) saveBuzzedLocked(es []buzzEntry) error {
	if !s.bread || s.nclosed {
		return errNotifyOff
	}
	b, err := encodeBuzzed(es)
	if err == nil {
		err = s.writeLedger(s.store.path(BuzzedFile), b)
	}
	if err != nil {
		log.Printf("phone: couldn't write %s: %v", BuzzedFile, err)
		return errNotifyOff
	}
	s.bled = es
	return nil
}

// saveSickLocked is saveBuzzedLocked for sick.json.
func (s *Server) saveSickLocked(l sickLedger) error {
	if !s.sread || s.nclosed {
		return errNotifyOff
	}
	b, err := encodeSick(l)
	if err == nil {
		err = s.writeLedger(s.store.path(SickFile), b)
	}
	if err != nil {
		log.Printf("phone: couldn't write %s: %v", SickFile, err)
		return errNotifyOff
	}
	s.sled = l
	return nil
}

// LastAccepted reads both ledgers, read-only, for when the push service
// last accepted a notification for each pairing (name and session): the
// health `pneu phone list` shows. No file is none.
func (s Store) LastAccepted() (map[string]time.Time, error) {
	out := map[string]time.Time{}
	note := func(phone, session string, at time.Time) {
		k := phone + "\x00" + session
		if at.After(out[k]) {
			out[k] = at
		}
	}
	b, err := readPrivate(s.path(BuzzedFile), MaxBuzzedFile)
	if err == nil {
		es, perr := parseBuzzed(b)
		if perr != nil {
			return out, fmt.Errorf("%s isn't one pneu wrote: %w", BuzzedFile, perr)
		}
		for _, e := range es {
			if e.Out == OutAccepted {
				note(e.Phone, e.Session, e.At)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return out, err
	}
	b, err = readPrivate(s.path(SickFile), MaxSickFile)
	if err == nil {
		l, perr := parseSick(b)
		if perr != nil {
			return out, fmt.Errorf("%s isn't one pneu wrote: %w", SickFile, perr)
		}
		for _, e := range l {
			for _, x := range e.Sends {
				if x.Out == OutAccepted {
					note(x.Phone, x.Session, x.At)
				}
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return out, err
	}
	return out, nil
}
