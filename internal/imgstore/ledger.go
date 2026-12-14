package imgstore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jmckible/pneu/internal/config"
)

// The ledger ($XDG_STATE_HOME/pneu/img/<account>) is what says a
// generation was handled (docs/trackers.md, R1), and which messages a
// prefetch pass has claimed. It outlives the cache: eviction deletes bytes
// and never a ledger line. One file per account, 0600 in the 0700
// directory, append-only:
//
//	start <unix seconds>     the proxy's start for the account, once
//	<64 hex>                 a generation prefetched, one a line
//	seen <64 hex>            sha256 of a Message-ID a pass has claimed
//
// A torn last line (no newline) is ignored when read and cut off when the
// file is next opened for writing, before anything is appended after it.
// A line of any other shape is ignored, so a build that predates one
// reads the rest (one before seen lines ignores them).
type ledger struct {
	start int64 // 0: no start
	// bad: a start is there and can't be read (or the file can't be):
	// not no start. The account's mail is then pending.
	bad  bool
	gens map[string]bool
	seen map[[sha256.Size]byte]bool
}

// seenPrefix begins a claim's line.
const seenPrefix = "seen "

// ledger is the account's ledger, read once and then kept: only this
// store writes it.
func (s *Store) ledger(account string) *ledger {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	return s.ledgerLocked(account)
}

// ledgerLocked is ledger with ledgerMu held.
func (s *Store) ledgerLocked(account string) *ledger {
	l := s.ledgers[account]
	if l == nil {
		l = readLedger(filepath.Join(s.state, account))
		s.ledgers[account] = l
	}
	return l
}

// ledgerView is what State needs of the account's ledger, read under its
// lock: Record and SetStart write the same ledger.
func (s *Store) ledgerView(account, name string) (start int64, bad, recorded bool) {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	l := s.ledgerLocked(account)
	return l.start, l.bad, l.gens[name]
}

func readLedger(path string) *ledger {
	l := &ledger{gens: map[string]bool{}, seen: map[[sha256.Size]byte]bool{}}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return l
	}
	if err != nil {
		l.bad = true
		return l
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		l.bad = true
		return l
	}
	b, err := io.ReadAll(f)
	if err != nil {
		l.bad = true
		return l
	}
	// The last line counts only once its newline is written.
	b = b[:bytes.LastIndexByte(b, '\n')+1]
	starts := 0
	for line := range bytes.SplitSeq(b, []byte{'\n'}) {
		switch {
		case ValidGen(string(line)):
			l.gens[string(line)] = true
		case bytes.HasPrefix(line, []byte(seenPrefix)):
			if k, ok := seenKeyOf(string(line[len(seenPrefix):])); ok {
				l.seen[k] = true
			}
		case bytes.HasPrefix(line, []byte("start")):
			starts++
			v, ok := bytes.CutPrefix(line, []byte("start "))
			n, err := strconv.ParseInt(string(v), 10, 64)
			if !ok || err != nil || n <= 0 || strconv.FormatInt(n, 10) != string(v) || starts > 1 {
				l.bad = true
			} else {
				l.start = n
			}
		}
	}
	if l.bad {
		l.start = 0
	}
	return l
}

// seenKey is a Message-ID's key in the ledger.
func seenKey(msgid string) [sha256.Size]byte { return sha256.Sum256([]byte(msgid)) }

// seenKeyOf reads a seen line's key: 64 lowercase hex.
func seenKeyOf(h string) ([sha256.Size]byte, bool) {
	var k [sha256.Size]byte
	if !ValidGen(h) {
		return k, false
	}
	hex.Decode(k[:], []byte(h))
	return k, true
}

// reread takes what the account's ledger file says, after a write to it
// failed: a failed append may have written its line whole before its sync
// failed, so memory is what the file says before the next answer (D7). A
// file that then can't be read is bad: the account's mail is pending.
// With ledgerMu held.
func (s *Store) reread(account string, l *ledger) {
	*l = *readLedger(filepath.Join(s.state, account))
}

// Start is the account's proxy start in unix seconds, 0 for none; bad: a
// start is there and can't be read, or the ledger can't be (no pass, and
// every message pending).
func (s *Store) Start(account string) (start int64, bad bool) {
	if !config.ValidName(account) {
		return 0, true
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	l := s.ledgerLocked(account)
	return l.start, l.bad
}

// Before says a file time t came before the start: a message every file
// of which is so is legacy. A file at the start's own second came under
// the proxy. State and the prefetch pass both decide by it.
func Before(t time.Time, start int64) bool { return t.Unix() < start }

// SetStart writes the account's proxy start, once: a ledger that has one,
// readable or not, is refused. A failed write leaves what the file then
// says (reread).
func (s *Store) SetStart(account string, t time.Time) error {
	if !config.ValidName(account) || t.Unix() <= 0 {
		return errName
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	l := s.ledgerLocked(account)
	if l.start != 0 || l.bad {
		return errors.New("imgstore: the account has a start")
	}
	if err := s.appendLines(account, []string{"start " + strconv.FormatInt(t.Unix(), 10)}); err != nil {
		s.reread(account, l)
		return err
	}
	l.start = t.Unix()
	return nil
}

// Record writes a generation's ledger line: the pass for it has ended,
// fetched or not. Its index must be committed first (an empty one if need
// be), or the generation would read as evicted and load at open; Prefetch
// writes both under the generation's lock.
func (s *Store) Record(account, name string) error {
	if !config.ValidName(account) || !ValidGen(name) {
		return errName
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	l := s.ledgerLocked(account)
	if l.gens[name] {
		return nil
	}
	if err := s.appendLines(account, []string{name}); err != nil {
		s.reread(account, l)
		return err
	}
	l.gens[name] = true
	return nil
}

// Seen says a pass has claimed the message (MarkSeen).
func (s *Store) Seen(account, msgid string) bool {
	if !config.ValidName(account) {
		return false
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	return s.ledgerLocked(account).seen[seenKey(msgid)]
}

// errBad is a write to a ledger that can't be read.
var errBad = errors.New("imgstore: the ledger can't be read")

// MarkSeen claims the messages ids names that aren't claimed yet, in one
// append, synced, and answers those it claimed: a claim already there was
// someone else's, and its message isn't this caller's to fetch for. A
// claim that fails claims nothing the caller may act on; memory is then
// what the file says (reread), and a claim it holds stands. A ledger that
// can't be read claims nothing: what it holds can't be told.
func (s *Store) MarkSeen(account string, ids []string) (fresh []string, err error) {
	if !config.ValidName(account) {
		return nil, errName
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	l := s.ledgerLocked(account)
	if l.bad {
		return nil, errBad
	}
	var lines []string
	var keys [][sha256.Size]byte
	took := map[[sha256.Size]byte]bool{}
	for _, id := range ids {
		k := seenKey(id)
		if l.seen[k] || took[k] {
			continue
		}
		took[k] = true
		keys = append(keys, k)
		fresh = append(fresh, id)
		lines = append(lines, seenPrefix+hex.EncodeToString(k[:]))
	}
	if len(lines) == 0 {
		return nil, nil
	}
	if err := s.appendLines(account, lines); err != nil {
		s.reread(account, l)
		return nil, err
	}
	for _, k := range keys {
		l.seen[k] = true
	}
	return fresh, nil
}

// appendLines appends lines to the account's ledger, first cutting off a
// torn last line, and syncs it, and the state directory once a process
// and whenever this made the file (settle).
func (s *Store) appendLines(account string, lines []string) error {
	path := filepath.Join(s.state, account)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	switch {
	case err == nil:
		s.owe(s.state)
	case errors.Is(err, fs.ErrExist):
		f, err = os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("imgstore: the ledger isn't a regular file")
	}
	end, err := completeEnd(f, fi.Size())
	if err != nil {
		return err
	}
	if end != fi.Size() {
		if err := f.Truncate(end); err != nil {
			return err
		}
	}
	if err := s.ledgerFault(false); err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte(strings.Join(lines, "\n")+"\n"), end); err != nil {
		return err
	}
	if err := s.ledgerFault(true); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return s.settle(s.state)
}

// ledgerFault is the test hook's verdict on a ledger write, before it
// (written false) and after it, before its sync (written true).
func (s *Store) ledgerFault(written bool) error {
	if s.ledgerFaults == nil {
		return nil
	}
	return s.ledgerFaults(written)
}

// completeEnd is the offset just past the file's last newline (0 for
// none), read backwards from size in blocks.
func completeEnd(f *os.File, size int64) (int64, error) {
	buf := make([]byte, 4096)
	for end := size; end > 0; {
		start := max(0, end-int64(len(buf)))
		b := buf[:end-start]
		if _, err := f.ReadAt(b, start); err != nil {
			return 0, err
		}
		if i := bytes.LastIndexByte(b, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}
