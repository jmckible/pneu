package imgstore

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/jmckible/pneu/internal/config"
)

// The cursor is where an account's last whole prefetch pass began: the
// notmuch revision it read before it listed ("uuid lastmod"), opaque here
// and parsed by the pass. One file per account in <StateDir>/.at (0600 in
// a 0700 directory, written to a temp name and renamed; .at is no
// account's name), the cursor and a newline: one without its newline is
// no cursor. Only .at's own entry is synced: a cursor lost or torn reads
// as none, and the next pass sweeps (syncing the rename would cost two
// syncs a pass to save one sweep).
const cursorDir = ".at"

// maxCursor bounds a cursor as written and as read, its newline aside.
const maxCursor = 256

// validCursor: printable ASCII, at most maxCursor bytes.
func validCursor(c string) bool {
	if c == "" || len(c) > maxCursor {
		return false
	}
	for i := 0; i < len(c); i++ {
		if c[i] < 0x20 || c[i] > 0x7e {
			return false
		}
	}
	return true
}

// Cursor is the account's cursor, "" when there is none or it can't be
// read.
func (s *Store) Cursor(account string) string {
	if !config.ValidName(account) {
		return ""
	}
	f, err := os.OpenFile(filepath.Join(s.state, cursorDir, account), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, maxCursor+2))
	if err != nil {
		return ""
	}
	c, ok := strings.CutSuffix(string(b), "\n")
	if !ok || !validCursor(c) {
		return ""
	}
	return c
}

// SetCursor writes the account's cursor.
func (s *Store) SetCursor(account, cursor string) error {
	if !config.ValidName(account) || !validCursor(cursor) {
		return errors.New("imgstore: not an account or a cursor")
	}
	dir := filepath.Join(s.state, cursorDir)
	made, err := ensureDir(dir)
	if err != nil {
		return err
	}
	if len(made) > 0 {
		s.owe(s.state)
	}
	if err := s.settle(s.state); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-") // 0600
	if err != nil {
		return err
	}
	_, err = f.WriteString(cursor + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, account))
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}
