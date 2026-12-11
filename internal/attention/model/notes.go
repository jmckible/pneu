package model

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// The owner's notes (docs/attention.md "As built: what the levels mean"):
// attention.txt beside config.json, their standing preferences in their
// own words, read once at startup. A model reads them; nothing else does.

// NotesFile is the notes' name in the config directory.
const NotesFile = "attention.txt"

// MaxNotes bounds the notes, in bytes.
const MaxNotes = 4 << 10

// NotesCode is why a notes file wasn't taken, a closed set; "" when it
// was, or when there is none.
type NotesCode string

const (
	NotesSymlink    NotesCode = "symlink"     // the path is a symlink
	NotesNotRegular NotesCode = "not-regular" // a directory, a FIFO, a device
	NotesOwner      NotesCode = "owner"       // not owned by pneu's uid
	NotesWritable   NotesCode = "writable"    // writable by its group or by anyone
	NotesTooLarge   NotesCode = "too-large"   // over MaxNotes
	NotesEncoding   NotesCode = "encoding"    // not valid UTF-8
	NotesControl    NotesCode = "control"     // a control character other than newline and tab
	NotesUnreadable NotesCode = "unreadable"  // it couldn't be opened or read
)

// NotesCodes are every NotesCode, for checks on the other side of a wire.
var NotesCodes = []NotesCode{NotesSymlink, NotesNotRegular, NotesOwner, NotesWritable, NotesTooLarge, NotesEncoding,
	NotesControl, NotesUnreadable}

// LoadNotes reads the notes at path: a regular file of ours, not group-
// or world-writable, opened O_NOFOLLOW, at most MaxNotes bytes of UTF-8
// with no control character but newline and tab. Refused, never cleaned.
// A missing file, or one holding only white space, is no notes and no
// failure. A failure is its code and no notes: the model runs without
// them.
func LoadNotes(path string) (string, NotesCode) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", ""
	case errors.Is(err, syscall.ELOOP):
		return "", NotesSymlink
	case err != nil:
		return "", NotesUnreadable
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", NotesUnreadable
	}
	if !fi.Mode().IsRegular() {
		return "", NotesNotRegular
	}
	if uid, ok := owner(fi); !ok || uid != os.Getuid() {
		return "", NotesOwner
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return "", NotesWritable
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxNotes+1))
	switch {
	case err != nil:
		return "", NotesUnreadable
	case len(b) > MaxNotes:
		return "", NotesTooLarge
	case !utf8.Valid(b):
		return "", NotesEncoding
	}
	s := string(b)
	if strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) >= 0 {
		return "", NotesControl
	}
	return strings.TrimSpace(s), ""
}

// version is the effective prompt version for these notes: PromptVersion,
// and with notes a short hash of them, so a change of notes is a change
// of prompt (the ledger's key; a model verdict made under another is
// judged again).
func version(notes string) string {
	v := strconv.Itoa(PromptVersion)
	if notes == "" {
		return v
	}
	sum := sha256.Sum256([]byte(notes))
	return v + "-" + hex.EncodeToString(sum[:4])
}
