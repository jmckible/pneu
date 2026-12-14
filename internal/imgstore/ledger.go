package imgstore

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/jmckible/pneu/internal/config"
)

// The ledger ($XDG_STATE_HOME/pneu/img/<account>) is what says a
// generation was handled (docs/trackers.md, R1). It outlives the cache:
// eviction deletes bytes and never a ledger line. One file per account,
// 0600 in the 0700 directory, append-only:
//
//	start <unix seconds>     the proxy's start for the account, once
//	<64 hex>                 a generation prefetched, one a line
//
// A torn last line (no newline) is ignored when read and cut off when the
// file is next opened for writing, before anything is appended after it.
type ledger struct {
	start int64 // 0: no start
	// bad: a start is there and can't be read (or the file can't be):
	// not no start. The account's mail is then pending.
	bad  bool
	gens map[string]bool
}

// ledger is the account's ledger, read once and then kept: only this
// store writes it.
func (s *Store) ledger(account string) *ledger {
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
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
	l := s.ledger(account)
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	return l.start, l.bad, l.gens[name]
}

func readLedger(path string) *ledger {
	l := &ledger{gens: map[string]bool{}}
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

// SetStart writes the account's proxy start, once: a ledger that has one,
// readable or not, is refused.
func (s *Store) SetStart(account string, t time.Time) error {
	if !config.ValidName(account) || t.Unix() <= 0 {
		return errName
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	l := s.ledgers[account]
	if l == nil {
		l = readLedger(filepath.Join(s.state, account))
		s.ledgers[account] = l
	}
	if l.start != 0 || l.bad {
		return errors.New("imgstore: the account has a start")
	}
	if err := appendLine(filepath.Join(s.state, account), "start "+strconv.FormatInt(t.Unix(), 10)); err != nil {
		return err
	}
	l.start = t.Unix()
	return nil
}

// Record writes a generation's ledger line: the pass for it has ended,
// fetched or not. Its index must be committed first (an empty one if need
// be), or the generation would read as evicted and load at open.
func (s *Store) Record(account, name string) error {
	if !config.ValidName(account) || !ValidGen(name) {
		return errName
	}
	s.ledgerMu.Lock()
	defer s.ledgerMu.Unlock()
	l := s.ledgers[account]
	if l == nil {
		l = readLedger(filepath.Join(s.state, account))
		s.ledgers[account] = l
	}
	if l.gens[name] {
		return nil
	}
	if err := appendLine(filepath.Join(s.state, account), name); err != nil {
		return err
	}
	l.gens[name] = true
	return nil
}

// appendLine appends line to the ledger at path, first cutting off a torn
// last line.
func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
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
	if _, err := f.WriteAt([]byte(line+"\n"), end); err != nil {
		return err
	}
	return f.Sync()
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
