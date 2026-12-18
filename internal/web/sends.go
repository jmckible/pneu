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

// OpenSendLog opens (creating) the log at dir and prunes it.
func OpenSendLog(dir string) (*SendLog, error) {
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	l := &SendLog{dir: dir, now: time.Now, inFlight: map[string]bool{}, pinned: map[string]time.Time{}, dups: map[string]map[string]time.Time{}}
	l.Prune()
	l.buildIndex()
	return l, nil
}

// buildIndex fills the duplicate index from the records on disk.
func (l *SendLog) buildIndex() {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		log.Printf("send log index: %v", err)
		return
	}
	l.files.Lock()
	defer l.files.Unlock()
	now := l.now()
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") {
			continue
		}
		var rec sendRecord
		b, err := os.ReadFile(filepath.Join(l.dir, name))
		if err != nil || json.Unmarshal(b, &rec) != nil || filepath.Base(l.path(rec.ID)) != name {
			continue
		}
		if now.Sub(rec.Reserved) < dupWindow {
			l.index(rec)
		}
	}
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
		err := l.write(old)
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
	if content != "" {
		if at, dup := l.duplicate(content, id, now); dup {
			l.release(id)
			return rec, false, &errDuplicate{At: at}
		}
	}
	rec = sendRecord{ID: id, Account: account, Hash: hash, Content: content, Reserved: now, Submitted: now}
	if err := l.write(rec); err != nil {
		l.release(id)
		return rec, false, err
	}
	l.index(rec)
	return rec, true, nil
}

// Settle outcomes: what settle found for the id, as POST /send/settle
// answers it (docs/phone-compose.md, section 2).
const (
	settleSending = "sending"
	settleChanged = "changed"
	settleSent    = "sent"
	settleNoCopy  = "sent-no-copy"
	settleMaybe   = "maybe"
	settleClosed  = "closed"
	settleNotSent = "not-sent"
)

// settle decides id for (account, hash) without sending: under the id's
// lock and files, the step reserve takes. An id with no record, or a
// rejected one, is written closed and answered not-sent; any other record
// is answered as it stands, and one that may have gone out with another
// account or hash is changed. files is held only for the one read and
// write, and mu is never taken while it is wanted.
func (l *SendLog) settle(id, account, hash string) (rec sendRecord, state string, err error) {
	l.mu.Lock()
	if l.inFlight[id] {
		l.mu.Unlock()
		return rec, settleSending, nil
	}
	l.inFlight[id] = true
	l.mu.Unlock()
	defer l.release(id)

	l.files.Lock()
	defer l.files.Unlock()
	old, found, err := l.read(id)
	if err != nil {
		return rec, "", err
	}
	if found {
		switch {
		case old.Result == sendClosed:
			return old, settleClosed, nil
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
	now := l.now().UTC()
	rec = sendRecord{ID: id, Account: account, Hash: hash, Reserved: now, Submitted: now, Result: sendClosed, Done: now}
	if err := l.write(rec); err != nil {
		return rec, "", err
	}
	if found {
		l.unindex(old)
	}
	return rec, settleNotSent, nil
}

// record writes rec's result over its reservation and releases the id.
func (l *SendLog) record(rec sendRecord, result, dest string) {
	defer l.release(rec.ID)
	l.files.Lock()
	defer l.files.Unlock()
	rec.Result, rec.Dest, rec.Done = result, dest, l.now().UTC()
	if err := l.write(rec); err != nil {
		// The reservation stands: the id now reads as unknown, which errs
		// toward never sending twice, and keeps its place in the index.
		log.Printf("send log %s: %v", rec.ID, err)
		return
	}
	l.index(rec)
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

// read loads id's record. A file that doesn't parse, or names another id,
// is an error: the draft isn't sent on a record nobody can read.
func (l *SendLog) read(id string) (sendRecord, bool, error) {
	var rec sendRecord
	b, err := os.ReadFile(l.path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, err
	}
	if err := json.Unmarshal(b, &rec); err != nil || rec.ID != id {
		return rec, false, fmt.Errorf("send log %s: unreadable record", l.path(id))
	}
	return rec, true, nil
}

// write replaces rec's file durably: once it returns, a crash leaves the
// new record or (had it failed) the old one, never a torn one.
func (l *SendLog) write(rec sendRecord) error {
	if l.writeErr != nil {
		if err := l.writeErr(rec); err != nil {
			return err
		}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	final := l.path(rec.ID)
	f, err := os.CreateTemp(l.dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), final); err != nil {
		return err
	}
	if l.syncErr != nil {
		if err := l.syncErr(); err != nil {
			return err
		}
	}
	return syncDir(l.dir)
}

// Prune drops records last submitted more than SendKeep ago (one that
// doesn't parse, by its file's time), never one in flight, and temp files
// an interrupted write left an hour or more ago. Each check and removal
// holds the files lock, so a record replaced meanwhile is never removed.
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
			err = l.write(rec)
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
		at := fi.ModTime()
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &rec) == nil {
			l.mu.Lock()
			_, pinned := l.pinned[rec.ID]
			busy := l.inFlight[rec.ID] || pinned
			l.mu.Unlock()
			if busy {
				return
			}
			switch {
			case !rec.Submitted.IsZero():
				at = rec.Submitted
			case !rec.Reserved.IsZero():
				at = rec.Reserved
			}
		}
		if now.Sub(at) <= SendKeep {
			return
		}
	default:
		return
	}
	if l.beforeRemove != nil {
		l.beforeRemove(p)
	}
	if os.Remove(p) == nil && rec.Content != "" && filepath.Base(l.path(rec.ID)) == name {
		l.unindex(rec)
	}
}
