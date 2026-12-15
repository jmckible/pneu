package phone

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"slices"
	"strconv"

	"github.com/jmckible/pneu/internal/control"
	"github.com/jmckible/pneu/internal/strictjson"
)

// resets.json (docs/phone-local.md, "As built: 1c"): per pairing, how
// many times `pneu phone reset` has been taken, which the shell's
// check-in answers as part of the reset mark. The daemon's own file,
// apart from phones.json so that a build that never knew it still reads
// phones.json; with subs.json's rules (0600 in the 0700 phone directory,
// O_NOFOLLOW, size-capped, parsed by token, temp + fsync + rename +
// fsync dir). A pairing is its name and session hash, as subs.json keys
// one: a removal or a re-pairing drops its entry where it drops the
// phone's subscriptions. Read once at Start; a file that doesn't read
// leaves resets refused, and the mark unknown, until a restart reads it,
// and is never written over.
//
// rmu orders the file's writes, as pmu does the pairing file's and nmu
// subs.json's: no write holds mu. A write takes the live set under mu,
// writes under rmu alone, and publishes, and arms, under mu once more,
// after checking the pairing is still the one it wrote for.

const (
	ResetsFile    = "resets.json"
	MaxResetsFile = 16 << 10
	// MaxResets is the bound a reset count stays under: the reset that
	// would reach it is refused (remove the phone and add it again).
	MaxResets     = 1000000
	resetsVersion = 1
)

// resetEntry is one pairing's count.
type resetEntry struct {
	Session string
	Count   uint64
}

// resetsMap is every pairing's count, by phone name.
type resetsMap map[string]resetEntry

type wireReset struct {
	Name    string `json:"name"`
	Session string `json:"session"`
	Count   uint64 `json:"count"`
}

// encodeResets is m's bytes, deterministic: phones by name.
func encodeResets(m resetsMap) ([]byte, error) {
	w := struct {
		Version int         `json:"version"`
		Phones  []wireReset `json:"phones"`
	}{resetsVersion, []wireReset{}}
	for _, n := range slices.Sorted(maps.Keys(m)) {
		w.Phones = append(w.Phones, wireReset{n, m[n].Session, m[n].Count})
	}
	b, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return nil, err
	}
	if len(b)+1 > MaxResetsFile {
		return nil, fmt.Errorf("%d bytes, past the %d the daemon reads", len(b)+1, MaxResetsFile)
	}
	return append(b, '\n'), nil
}

// parseResets reads resets.json's bytes by token: exactly the known keys,
// each once, no null, nothing after, every field bounded. A file that
// breaks any of it is refused whole.
func parseResets(b []byte) (resetsMap, error) {
	m := resetsMap{}
	var version uint64
	seen := map[string]bool{}
	err := strictjson.Whole(b, func(dec *json.Decoder, key string) error {
		seen[key] = true
		switch key {
		case "version":
			var err error
			version, err = strictjson.Uint(dec, 1000)
			return err
		case "phones":
			return strictjson.Array(dec, MaxPhones, func(int) error {
				var w wireReset
				got := map[string]bool{}
				err := strictjson.Object(dec, func(k string) error {
					got[k] = true
					var err error
					switch k {
					case "name":
						w.Name, err = strictjson.String(dec, 64)
					case "session":
						w.Session, err = strictjson.String(dec, 64)
					case "count":
						w.Count, err = strictjson.Uint(dec, MaxResets-1)
					default:
						return strictjson.ErrUnknown
					}
					return err
				})
				switch {
				case err != nil:
					return err
				case len(got) != 3:
					return errors.New("fields missing")
				case !control.ValidPhoneName(w.Name) || !ValidHash(w.Session) || w.Count == 0:
					return errors.New("bad name, session or count")
				case m[w.Name] != (resetEntry{}):
					return fmt.Errorf("phone %s twice", w.Name)
				}
				m[w.Name] = resetEntry{w.Session, w.Count}
				return nil
			})
		}
		return strictjson.ErrUnknown
	})
	if err != nil {
		return nil, err
	}
	if !seen["version"] || !seen["phones"] {
		return nil, errors.New("fields missing")
	}
	if version != resetsVersion {
		return nil, fmt.Errorf("version %d, want %d", version, resetsVersion)
	}
	return m, nil
}

// loadResets reads resets.json at Start. One that isn't there is none.
func (s *Server) loadResets() {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := readPrivate(s.store.path(ResetsFile), MaxResetsFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s.resets = resetsMap{}
	case err != nil:
		log.Printf("phone: %s can't be read; resets are refused until pneu restarts with it fixed or removed", ResetsFile)
		s.rbroken = true
	default:
		m, err := parseResets(b)
		if err != nil {
			log.Printf("phone: %s isn't one pneu wrote (%v); resets are refused until pneu restarts with it fixed or removed", ResetsFile, err)
			s.rbroken = true
			return
		}
		s.resets = m
	}
}

// liveResetsLocked is s.resets less the entries of pairings the live
// generation no longer holds (removed, paired again, being paired); under
// mu.
func (s *Server) liveResetsLocked() resetsMap {
	next := resetsMap{}
	for name, e := range s.resets {
		if r := s.file.Lookup(name); r != nil && r.State == Paired && equalHex(r.Session, e.Session) {
			next[name] = e
		}
	}
	return next
}

// writeResetsRLocked writes m to resets.json; under rmu, never mu. It
// publishes nothing.
func (s *Server) writeResetsRLocked(m resetsMap) error {
	if s.rbroken || s.roff {
		return errResetsOff
	}
	b, err := encodeResets(m)
	if err == nil {
		err = s.writeResets(s.store.path(ResetsFile), b)
	}
	if err != nil {
		log.Printf("phone: couldn't write %s: %v", ResetsFile, err)
	}
	return err
}

// readBackResets is resets.json as it is on disk now, after a write that
// reported an error: the error can come after the rename, the new bytes
// in place.
func (s *Server) readBackResets() (resetsMap, bool) {
	b, err := readPrivate(s.store.path(ResetsFile), MaxResetsFile)
	if err != nil {
		return nil, false
	}
	m, err := parseResets(b)
	return m, err == nil
}

// errResetsOff: resets.json didn't read at Start, or Close has fenced it.
var errResetsOff = errors.New("resets are unavailable: see the daemon's log")

// errResetsWrite: a write that changed nothing on disk.
var errResetsWrite = fmt.Errorf("couldn't write %s; nothing changed (see the daemon's log)", ResetsFile)

// pruneResets drops the counts of pairings the live generation no longer
// holds. A reload calls it before its ack, Start after the first
// generation, as with the subscriptions.
func (s *Server) pruneResets() error {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	s.mu.Lock()
	broken := s.rbroken
	next := s.liveResetsLocked()
	gone := len(s.resets) - len(next)
	s.mu.Unlock()
	if broken || gone == 0 {
		return nil
	}
	if err := s.writeResetsRLocked(next); err != nil {
		if errors.Is(err, errResetsOff) {
			return err
		}
		return errResetsWrite
	}
	s.mu.Lock()
	s.resets = next
	s.mu.Unlock()
	log.Printf("phone: dropped the reset count of %d phone(s) removed or paired again", gone)
	return nil
}

// markDomain separates the mark's hash from every other hash of a
// session.
const markDomain = "pneu-reset-mark\x00"

// markLocked is the reset mark the check-in answers r's session with:
// the first 16 hex digits of a hash of the pairing's session hash, and
// its count; "" while resets.json is unread. Each pairing has a session
// of its own, so its mark is none of an earlier pairing's, whenever
// either was made. The phone holds the token the session hash is made
// from, so the mark tells it nothing.
func (s *Server) markLocked(r Record) string {
	if s.rbroken || s.resets == nil {
		return ""
	}
	var n uint64
	if e, ok := s.resets[r.Name]; ok && equalHex(e.Session, r.Session) {
		n = e.Count
	}
	return SHA(markDomain + r.Session)[:16] + "." + strconv.FormatUint(n, 10)
}
