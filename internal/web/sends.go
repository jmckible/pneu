package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// SendKeep is how long a send's record is kept: the stated limit of the
// guarantee that a draft is never sent twice. compose.js gives a draft
// whose id is older than this a new one.
const SendKeep = 30 * 24 * time.Hour

// sendPruneEvery bounds how often reserve prunes on its way past.
const sendPruneEvery = 24 * time.Hour

// Send outcomes as recorded. A reservation with none is outcome unknown:
// the server stopped between reserving and recording, and Gmail may or
// may not have the message.
const (
	sendAccepted = "accepted" // Gmail took it and the local copy was stored
	sendNoCopy   = "accepted-no-local-copy"
	sendRejected = "rejected" // provably never reached Gmail: the id is free again
	sendUnknown  = "unknown"  // gmi ran and failed without proving either way
	// sendClosed: settled (POST /send/settle) with nothing sent under the
	// id, and nothing ever will be. reserve treats it as a found record,
	// never as free.
	sendClosed = "closed"
)

// dupWindow is how long a message identical to one sent, or that may have
// been, is refused (docs/phone-compose.md, section 5).
const dupWindow = 24 * time.Hour

// sendRecord is one draft id's file in the send log.
type sendRecord struct {
	ID       string    `json:"id"` // the Message-ID, which is the draft id
	Account  string    `json:"account"`
	Hash     string    `json:"hash"`              // outgoing.hash
	Content  string    `json:"content,omitempty"` // outgoing.content, the duplicate index's key; "" matches nothing
	Reserved time.Time `json:"reserved"`
	// Submitted is the last submit of this id, first or replayed: the one
	// clock retention runs on, as compose.js's idAt does.
	Submitted time.Time `json:"submitted"`
	Result    string    `json:"result,omitempty"`
	Dest      string    `json:"dest,omitempty"` // sendAccepted: where the send redirected
	Done      time.Time `json:"done,omitzero"`
}

// SendLog makes sends idempotent across restarts (docs/client.md N7): a
// reservation is on disk before gmi is handed the message, and the result
// replaces it after. Records live one per draft id in a 0700 directory,
// each written whole (temp, fsync, rename, fsync the directory).
type SendLog struct {
	dir string
	now func() time.Time
	// lock is sends.lock in dir, flocked for the log's life: one SendLog
	// on a directory at a time, since the per-id locks and the duplicate
	// index are this one's alone.
	lock *os.File
	// unsure: a record couldn't be read or validated at open (or the
	// directory listed), or Prune met one since, so the index may miss a
	// blocker. Never cleared; set under files once the log is shared:
	// every fresh reservation and every settle that would close an id is
	// refused (errUnsure).
	unsure bool
	// closed: Close has run, under files. Every later write fails
	// (errLogClosed), and Prune removes nothing: the directory may be
	// another log's by then.
	closed bool

	mu        sync.Mutex
	inFlight  map[string]bool // draft ids between reserve and record: the per-draft lock
	lastPrune time.Time
	// files serializes every read-decide-write on the log's files, so
	// Prune can't remove a record reserve has just replaced.
	files sync.Mutex
	// pinned are replays whose refresh write failed, by id, with the
	// submit time to write: Prune keeps them and retries the write.
	pinned map[string]time.Time
	// dups is the duplicate index under files: content -> id -> Reserved,
	// for each record with a content that isn't rejected or closed and
	// was reserved within dupWindow (expiry is judged at check time). Built
	// at open and kept by the log's own writes.
	dups map[string]map[string]time.Time
	// beforeRemove runs between Prune's check and its removal; writeErr
	// fails write before it touches the disk, syncErr after the rename.
	// Tests only.
	beforeRemove func(path string)
	writeErr     func(rec sendRecord) error
	syncErr      func() error
}

// SendsPath is $XDG_STATE_HOME/pneu/sends, default ~/.local/state/pneu/sends.
func SendsPath() (string, error) {
	dir, err := stateDir()
	return filepath.Join(dir, "sends"), err
}

// sendLockFile is the log's lifetime lock, inside its directory and never
// replaced.
const sendLockFile = "sends.lock"

// OpenSendLog opens (creating) the log at dir, takes its lock, reads and
// validates every record into the duplicate index, and only then prunes
// it. A directory another SendLog holds is refused.
func OpenSendLog(dir string) (*SendLog, error) {
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, sendLockFile)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("send log: lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("send log: %s is held by another pneu", path)
		}
		return nil, fmt.Errorf("send log: lock: %w", err)
	}
	l := &SendLog{dir: dir, now: time.Now, lock: f, inFlight: map[string]bool{}, pinned: map[string]time.Time{}, dups: map[string]map[string]time.Time{}}
	l.buildIndex()
	l.Prune()
	return l, nil
}

// Close lets the directory's lock go, once the server is done with the
// log (Server.CloseSends, after joining every send). A write through the
// log after it fails.
func (l *SendLog) Close() error {
	l.files.Lock()
	defer l.files.Unlock()
	l.closed = true
	if l.lock == nil {
		return nil
	}
	err := l.lock.Close() // closing the only descriptor releases the flock
	l.lock = nil
	return err
}

// buildIndex fills the duplicate index from the records on disk. A record
// it can't read, parse or validate (parseRecord), or a listing that fails,
// leaves the log unsure: skipping it could let a duplicate through. Logged
// by the file's name (a hash) and a fixed category, never the error's
// words.
func (l *SendLog) buildIndex() {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		l.unsure = true
		log.Print("send log index: the directory can't be listed; fresh sends refused")
		return
	}
	l.files.Lock()
	defer l.files.Unlock()
	now := l.now()
	bad := func(name, why string) {
		l.unsure = true
		log.Printf("send log index: %s: %s; fresh sends refused", name, why)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		if !e.Type().IsRegular() {
			bad(name, "not a regular file")
			continue
		}
		b, err := os.ReadFile(filepath.Join(l.dir, name))
		if err != nil {
			bad(name, "unreadable")
			continue
		}
		rec, ok := l.parseRecord(name, b)
		if !ok {
			bad(name, "malformed")
			continue
		}
		if now.Sub(rec.Reserved) < dupWindow {
			l.index(rec)
		}
	}
}

// parseRecord reads b as the record in the file name: it must parse, name
// the id whose file it is, and hold every field every write sets (account,
// hash, reserved, submitted) and a result that is none or one of the five.
// A record without content (from before it) is valid.
func (l *SendLog) parseRecord(name string, b []byte) (sendRecord, bool) {
	var rec sendRecord
	if json.Unmarshal(b, &rec) != nil || rec.ID == "" || filepath.Base(l.path(rec.ID)) != name {
		return rec, false
	}
	switch rec.Result {
	case "", sendAccepted, sendNoCopy, sendRejected, sendUnknown, sendClosed:
	default:
		return rec, false
	}
	ok := rec.Account != "" && rec.Hash != "" && !rec.Reserved.IsZero() && !rec.Submitted.IsZero()
	return rec, ok
}

// index adds rec to the duplicate index, or takes its id out when it is
// rejected or closed. files is held.
func (l *SendLog) index(rec sendRecord) {
	if rec.Content == "" {
		return
	}
	if rec.Result == sendRejected || rec.Result == sendClosed {
		l.unindex(rec)
		return
	}
	ids := l.dups[rec.Content]
	if ids == nil {
		ids = map[string]time.Time{}
		l.dups[rec.Content] = ids
	}
	ids[rec.ID] = rec.Reserved
}

// unindex takes rec's id, and only its, out of the index. files is held.
func (l *SendLog) unindex(rec sendRecord) {
	if ids := l.dups[rec.Content]; ids != nil {
		delete(ids, rec.ID)
		if len(ids) == 0 {
			delete(l.dups, rec.Content)
		}
	}
}

// duplicate is the earliest reservation of another id with content within
// dupWindow of now, dropping the entries it finds expired. files is held.
func (l *SendLog) duplicate(content, id string, now time.Time) (time.Time, bool) {
	var at time.Time
	found := false
	for other, reserved := range l.dups[content] {
		switch {
		case now.Sub(reserved) >= dupWindow:
			delete(l.dups[content], other)
		case other != id && (!found || reserved.Before(at)):
			at, found = reserved, true
		}
	}
	if len(l.dups[content]) == 0 {
		delete(l.dups, content)
	}
	return at, found
}

// privateDir makes dir, or makes the one there, 0700.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s: not a directory", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// syncDir makes a rename in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

var errInFlight = errors.New("send in flight")

// errStopping refuses a fresh reservation once the server has begun to
// stop (Server.StopSends): nothing was written, and the id stays free.
var errStopping = errors.New("pneu is stopping")

// errLogClosed fails a write through a log that has been closed.
var errLogClosed = errors.New("the send log is closed")

// errUnsure refuses a fresh reservation, and a settle that would close an
// id, on a log that couldn't read every record at open (SendLog.unsure).
var errUnsure = errors.New("the send log couldn't read every record")

// errDuplicate refuses a fresh reservation: another id with the same
// content and account was reserved at At, within dupWindow, and isn't
// rejected or closed. Nothing was written for the refused id.
type errDuplicate struct{ At time.Time }

func (e *errDuplicate) Error() string { return "an identical message was sent, or may have been" }

// reserve takes the draft id's lock and returns its record, if any. With
// no record, or a rejected one, it writes a reservation for (account, hash,
// content) first and fresh is true: the caller may send, and must end with
// record. Otherwise it refreshes the record's Submitted, and the caller
// answers from the record and must release. The error is errInFlight when
// another request holds the id, and *errDuplicate when the content (not
// "") matches another id's in the index: the check and the reservation
// are one step under files, so two fresh ids with the same content can't
// both pass.
func (l *SendLog) reserve(id, account, hash, content string) (rec sendRecord, fresh bool, err error) {
	return l.reserveIf(true, id, account, hash, content)
}

// reserveIf is reserve, but with admit false a fresh reservation is
// refused (errStopping) and nothing written; a found record is answered as
// ever.
func (l *SendLog) reserveIf(admit bool, id, account, hash, content string) (rec sendRecord, fresh bool, err error) {
	l.mu.Lock()
	if l.inFlight[id] {
		l.mu.Unlock()
		return rec, false, errInFlight
	}
	l.inFlight[id] = true
	prune := l.now().Sub(l.lastPrune) > sendPruneEvery
	l.mu.Unlock()
	if prune {
		l.Prune()
	}

	l.files.Lock()
	defer l.files.Unlock()
	now := l.now().UTC()
	old, found, err := l.read(id)
	if err != nil {
		l.release(id)
		return rec, false, err
	}
	if found && old.Result != sendRejected {
		old.Submitted = now
		_, err := l.write(old)
		l.mu.Lock()
		_, was := l.pinned[id]
		if err != nil {
			// Still answered from the record; pinned so Prune keeps it
			// and retries the refresh (a crash first leaves the old date).
			l.pinned[id] = now
		} else {
			delete(l.pinned, id)
		}
		l.mu.Unlock()
		if err != nil && !was {
			log.Printf("send log %s: refresh: %v", id, err)
		}
		return old, false, nil
	}
	if !admit {
		l.release(id)
		return rec, false, errStopping
	}
	if l.unsure {
		l.release(id)
		return rec, false, errUnsure
	}
	if content != "" {
		if at, dup := l.duplicate(content, id, now); dup {
			l.release(id)
			return rec, false, &errDuplicate{At: at}
		}
	}
	rec = sendRecord{ID: id, Account: account, Hash: hash, Content: content, Reserved: now, Submitted: now}
	landed, err := l.write(rec)
	if landed {
		// On disk, durable or not: the index follows what a reopen reads.
		if found {
			l.unindex(old)
		}
		l.index(rec)
	}
	if err != nil {
		l.release(id)
		return rec, false, err
	}
	return rec, true, nil
}

// Settle outcomes: what settle found for the id, as POST /send/settle
// answers it (docs/phone-compose.md, section 2). A closed id is answered
// not-sent, as one settle closing it is: the page goes on with a new id.
const (
	settleSending = "sending"
	settleChanged = "changed"
	settleSent    = "sent"
	settleNoCopy  = "sent-no-copy"
	settleMaybe   = "maybe"
	settleNotSent = "not-sent"
)

// noForm is the hash of a record closed by a settle whose form didn't
// prepare (docs/phone-compose.md, section 2): no hash is hex, so it
// matches nothing, and a closed record's hash is never compared.
const noForm = "no-form"

// settle decides id for (account, hash) without sending: under the id's
// lock and files, the step reserve takes. An id with no record, or a
// rejected one, is written closed and answered not-sent; a closed one is
// answered not-sent as it stands; any other record is answered as it
// stands, and one that may have gone out with another account or hash is
// changed. hash "" is a form that didn't prepare: no record that may have
// gone out matches it, and a record it closes says noForm. files is held
// only for the one read and write, and mu is never taken while it is
// wanted. On not-sent, then runs after files is let go and before the id
// is: the draft's files move to the id the page goes on with, and a
// failure is the error, with the closed record left for the next settle.
func (l *SendLog) settle(id, account, hash string, then func() error) (rec sendRecord, state string, err error) {
	l.mu.Lock()
	if l.inFlight[id] {
		l.mu.Unlock()
		return rec, settleSending, nil
	}
	l.inFlight[id] = true
	l.mu.Unlock()
	defer l.release(id)

	rec, state, err = l.settleFiles(id, account, hash)
	if err == nil && state == settleNotSent && then != nil {
		if err = then(); err != nil {
			return rec, "", err
		}
	}
	return rec, state, err
}

// settleFiles is settle's one read and write, under files.
func (l *SendLog) settleFiles(id, account, hash string) (rec sendRecord, state string, err error) {
	l.files.Lock()
	defer l.files.Unlock()
	old, found, err := l.read(id)
	if err != nil {
		return rec, "", err
	}
	if found {
		switch {
		case old.Result == sendClosed:
			return old, settleNotSent, nil
		case old.Result == sendRejected:
		case old.Account != account || old.Hash != hash:
			return old, settleChanged, nil
		case old.Result == sendAccepted:
			return old, settleSent, nil
		case old.Result == sendNoCopy:
			return old, settleNoCopy, nil
		default: // unknown, or a reservation with no result
			return old, settleMaybe, nil
		}
	}
	if l.unsure {
		return rec, "", errUnsure
	}
	if hash == "" {
		hash = noForm
	}
	now := l.now().UTC()
	rec = sendRecord{ID: id, Account: account, Hash: hash, Reserved: now, Submitted: now, Result: sendClosed, Done: now}
	landed, err := l.write(rec)
	if landed && found {
		l.unindex(old)
	}
	if err != nil {
		return rec, "", err
	}
	return rec, settleNotSent, nil
}

// record writes rec's result over its reservation and releases the id. An
// error says the result isn't durably on disk: had the rename not landed,
// the reservation stands and the id reads as unknown, which errs toward
// never sending twice. The index follows the disk either way.
func (l *SendLog) record(rec sendRecord, result, dest string) error {
	defer l.release(rec.ID)
	l.files.Lock()
	defer l.files.Unlock()
	rec.Result, rec.Dest, rec.Done = result, dest, l.now().UTC()
	landed, err := l.write(rec)
	if landed {
		l.index(rec)
	}
	if err != nil {
		log.Printf("send log %s: %v", rec.ID, err)
	}
	return err
}

func (l *SendLog) release(id string) {
	l.mu.Lock()
	delete(l.inFlight, id)
	l.mu.Unlock()
}

func (l *SendLog) path(id string) string {
	sum := sha256.Sum256([]byte(id))
	return filepath.Join(l.dir, hex.EncodeToString(sum[:])+".json")
}

// read loads id's record. A file that isn't a valid record (parseRecord)
// of id is an error: the draft isn't sent on a record nobody can read.
func (l *SendLog) read(id string) (sendRecord, bool, error) {
	p := l.path(id)
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return sendRecord{}, false, nil
	}
	if err != nil {
		return sendRecord{}, false, err
	}
	rec, ok := l.parseRecord(filepath.Base(p), b)
	if !ok || rec.ID != id {
		return sendRecord{}, false, fmt.Errorf("send log %s: unreadable record", p)
	}
	return rec, true, nil
}

// write replaces rec's file durably: once it returns nil, a crash leaves
// the new record or (had it failed) the old one, never a torn one. landed
// says the rename happened, so the new record is what a read sees now,
// even when err says it may not survive a crash.
func (l *SendLog) write(rec sendRecord) (landed bool, err error) {
	if l.closed {
		return false, errLogClosed
	}
	if l.writeErr != nil {
		if err := l.writeErr(rec); err != nil {
			return false, err
		}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return false, err
	}
	final := l.path(rec.ID)
	f, err := os.CreateTemp(l.dir, ".tmp-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return false, err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(f.Name(), final); err != nil {
		return false, err
	}
	if l.syncErr != nil {
		if err := l.syncErr(); err != nil {
			return true, err
		}
	}
	return true, syncDir(l.dir)
}

// Prune drops records last submitted more than SendKeep ago, never one in
// flight or pinned, and temp files an interrupted write left an hour or
// more ago. A record it can't read or validate is never removed: it is the
// evidence that makes the log unsure, which Prune sets (at open too, where
// the index has already read it). Each check and removal holds the files
// lock, so a record replaced meanwhile is never removed, and the removal
// holds mu from its last protection check, so an id taken meanwhile keeps
// its record.
func (l *SendLog) Prune() {
	now := l.now()
	l.mu.Lock()
	l.lastPrune = now
	l.mu.Unlock()
	l.retryPinned()
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		log.Printf("send log prune: %v", err)
		return
	}
	for _, e := range entries {
		l.pruneOne(e.Name(), now)
	}
	// Expired entries block nothing; dropping them only bounds the memory.
	l.files.Lock()
	for content := range l.dups {
		l.duplicate(content, "", now)
	}
	l.files.Unlock()
}

// retryPinned writes the refreshes that failed, unpinning each that lands.
func (l *SendLog) retryPinned() {
	l.mu.Lock()
	ids := maps.Clone(l.pinned)
	l.mu.Unlock()
	for id, at := range ids {
		l.files.Lock()
		// Always rewrite: a failure after the rename (the directory sync)
		// leaves the new time visible but not durable, so reading it back
		// proves nothing.
		rec, found, err := l.read(id)
		if err == nil && found {
			if rec.Submitted.Before(at) {
				rec.Submitted = at.UTC()
			}
			_, err = l.write(rec)
		}
		l.files.Unlock()
		if err == nil {
			l.mu.Lock()
			if l.pinned[id].Equal(at) {
				delete(l.pinned, id)
			}
			l.mu.Unlock()
		}
	}
}

func (l *SendLog) pruneOne(name string, now time.Time) {
	l.files.Lock()
	defer l.files.Unlock()
	if l.closed {
		return
	}
	p := filepath.Join(l.dir, name)
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return
	}
	var rec sendRecord
	switch {
	case strings.HasPrefix(name, ".tmp-"):
		if now.Sub(fi.ModTime()) < time.Hour {
			return
		}
	case strings.HasSuffix(name, ".json"):
		if l.protected(name) {
			return
		}
		b, err := os.ReadFile(p)
		var ok bool
		if err == nil {
			rec, ok = l.parseRecord(name, b)
		}
		if !ok {
			if !l.unsure {
				l.unsure = true
				log.Printf("send log prune: %s: kept, unreadable; fresh sends refused", name)
			}
			return
		}
		if now.Sub(rec.Submitted) <= SendKeep {
			return
		}
	default:
		return
	}
	if l.beforeRemove != nil {
		l.beforeRemove(p)
	}
	// mu from the last check through the removal: an id reserve or settle
	// takes now waits for files with its record still there.
	l.mu.Lock()
	defer l.mu.Unlock()
	if strings.HasSuffix(name, ".json") && l.protectedLocked(name) {
		return
	}
	if os.Remove(p) == nil && rec.Content != "" {
		l.unindex(rec)
	}
}

// protected reports whether name is the file of an id in flight or pinned:
// Prune keeps it whether or not it can be read, since its age is then the
// file's, and a deleted record would answer as no record.
func (l *SendLog) protected(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.protectedLocked(name)
}

// protectedLocked is protected with mu held.
func (l *SendLog) protectedLocked(name string) bool {
	for id := range l.inFlight {
		if filepath.Base(l.path(id)) == name {
			return true
		}
	}
	for id := range l.pinned {
		if filepath.Base(l.path(id)) == name {
			return true
		}
	}
	return false
}
