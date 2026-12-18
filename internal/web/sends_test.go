package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
)

// reopen is a new process on l's directory: l lets its lock go first.
func reopen(t *testing.T, l *SendLog) *SendLog {
	t.Helper()
	l.Close()
	l2, err := OpenSendLog(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l2.Close() })
	return l2
}

// sendRecordOf reads the send log's record for the form's draft id.
func sendRecordOf(t *testing.T, s *Server, v url.Values) (sendRecord, bool) {
	t.Helper()
	rec, found, err := s.Sends.read(v.Get("message_id"))
	if err != nil {
		t.Fatal(err)
	}
	return rec, found
}

func setSend(fx tagFixture, out string, err error) {
	fx.sync.mu.Lock()
	fx.sync.sendOut, fx.sync.sendErr = out, err
	fx.sync.mu.Unlock()
}

// The reservation is on disk, durably, before gmi is handed the message.
func TestSendReservesFirst(t *testing.T) {
	fx := newTagFixture(t)
	v := replyForm(t, fx.s, "personal", cabin3, false).values
	var during sendRecord
	var found bool
	fx.sync.onSend = func() { during, found = sendRecordOf(t, fx.s, v) }
	if w := postSend(fx.s, v); w.Code != http.StatusSeeOther {
		t.Fatalf("send: %d", w.Code)
	}
	if !found || during.Result != "" || during.Account != "personal" || during.Hash == "" || during.Reserved.IsZero() {
		t.Fatalf("record during Send: %+v (found %v)", during, found)
	}
	after, _ := sendRecordOf(t, fx.s, v)
	if after.Result != sendAccepted || !strings.HasPrefix(after.Dest, "/t/personal/") || after.Hash != during.Hash {
		t.Errorf("record after: %+v", after)
	}
	// Same id, same content: the recorded answer, not a second send.
	w := postSend(fx.s, v)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != after.Dest+sentFragment || fx.sync.sends() != 1 {
		t.Errorf("replay: %d %q, %d sends", w.Code, w.Header().Get("Location"), fx.sync.sends())
	}
	// Same id, different content: refused.
	v.Set("body", "an edited body\n"+v.Get("body"))
	w = postSend(fx.s, v)
	if w.Code != http.StatusConflict || parseForm(t, w.Body.String()).err != msgChanged || fx.sync.sends() != 1 {
		t.Errorf("edited replay: %d, %d sends", w.Code, fx.sync.sends())
	}
	// So is the same content from the other account.
	v.Set("account", "work")
	if w := postSend(fx.s, v); w.Code != http.StatusConflict || fx.sync.sends() != 1 {
		t.Errorf("other account: %d, %d sends", w.Code, fx.sync.sends())
	}
}

// A reservation with no result (the server stopped mid-send) is unknown
// after a restart: never sent again, and said so.
func TestSendCrashIsUnknown(t *testing.T) {
	fx := newTagFixture(t)
	v := replyForm(t, fx.s, "personal", cabin3, false).values
	fx.sync.onSend = func() { panic(http.ErrAbortHandler) } // the process dies inside gmi send
	func() {
		defer func() { recover() }()
		postSend(fx.s, v)
	}()
	fx.sync.onSend = nil
	if rec, found := sendRecordOf(t, fx.s, v); !found || rec.Result != "" {
		t.Fatalf("after the crash: %+v (found %v)", rec, found)
	}
	// A new server on the same log.
	s2 := serverFor(t, fx.env.Accounts)
	s2.Syncer = fx.sync
	s2.Sends = reopen(t, fx.s.Sends)
	w := postSend(s2, v)
	if w.Code != http.StatusConflict || parseForm(t, w.Body.String()).err != msgMaybeSent {
		t.Fatalf("after restart: %d %q", w.Code, w.Body)
	}
	if n := fx.sync.sends(); n != 0 { // the crash came before the fake counted one
		t.Errorf("%d sends after the restart", n)
	}
}

// Which failures free the draft id for another try (with any content),
// and which leave it unknown.
func TestSendFailureOutcomes(t *testing.T) {
	http400 := `sending message, from: x..` + "\n" + `googleapiclient.errors.HttpError: <HttpError 400 when requesting https://gmail.googleapis.com/gmail/v1/users/me/messages/send?alt=json returned "Invalid To header">`
	cases := []struct {
		name   string
		out    string
		err    error
		status int
		msg    string
		result string
		free   bool
	}{
		{"busy: gmi never started", "", fmt.Errorf("%w: %w", gmi.ErrBusy, context.DeadlineExceeded), 503, msgBusy, sendRejected, true},
		{"failed before the send line", "Traceback\ngoogle.auth.exceptions.RefreshError: invalid_grant", errors.New("gmi send [personal]: exit 1: invalid_grant"), 502, "Not sent:", sendRejected, true},
		// httplib2 resends a POST whose connection dropped, and lieer makes
		// more requests after the send: a 4xx after the send line proves nothing.
		{"4xx after the send line", http400, errors.New("gmi send [personal]: exit 1: HttpError 400"), 502, msgMaybeSent, sendUnknown, false},
		{"timed out mid-call", "sending message, from: x..\nTimeoutError: The read operation timed out", errors.New("gmi send [personal]: exit 1: TimeoutError"), 502, msgMaybeSent, sendUnknown, false},
		{"accepted, no local copy", "sending message, from: x..\nreceiving content (1) ...\nXapianError", errors.New("gmi send [personal]: exit 1: XapianError"), 502, msgSentNoCopy, sendNoCopy, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newTagFixture(t)
			v := replyForm(t, fx.s, "personal", cabin3, false).values
			setSend(fx, c.out, c.err)
			w := postSend(fx.s, v)
			if got := parseForm(t, w.Body.String()).err; w.Code != c.status || !strings.HasPrefix(got, c.msg) {
				t.Fatalf("%d %q", w.Code, got)
			}
			if rec, _ := sendRecordOf(t, fx.s, v); rec.Result != c.result {
				t.Errorf("recorded %q", rec.Result)
			}
			// The user edits and presses Send again; gmi would succeed now.
			setSend(fx, "", nil)
			v.Set("body", "edited\n"+v.Get("body"))
			w = postSend(fx.s, v)
			if c.free {
				if w.Code != http.StatusSeeOther || fx.sync.sends() != 2 {
					t.Errorf("retry: %d, %d sends", w.Code, fx.sync.sends())
				}
				return
			}
			if w.Code != http.StatusConflict || fx.sync.sends() != 1 {
				t.Errorf("retry: %d, %d sends", w.Code, fx.sync.sends())
			}
		})
	}
}

// A second submit while the first is still in gmi is refused at once.
func TestSendInFlight(t *testing.T) {
	fx := newTagFixture(t)
	v := replyForm(t, fx.s, "personal", cabin3, false).values
	started, release := make(chan struct{}), make(chan struct{})
	fx.sync.onSend = func() { close(started); <-release }
	done := make(chan int)
	go func() { done <- postSend(fx.s, v).Code }()
	<-started
	w := postSend(fx.s, v)
	if w.Code != http.StatusConflict || parseForm(t, w.Body.String()).err != msgSending {
		t.Errorf("second submit: %d", w.Code)
	}
	close(release)
	if code := <-done; code != http.StatusSeeOther {
		t.Errorf("first submit: %d", code)
	}
	if n := fx.sync.sends(); n != 1 {
		t.Errorf("%d sends", n)
	}
}

// No send log, no send: never a send nothing can deduplicate.
func TestSendNeedsLog(t *testing.T) {
	fx := newTagFixture(t)
	fx.s.Sends = nil
	v := replyForm(t, fx.s, "personal", cabin3, false).values
	if w := postSend(fx.s, v); w.Code != http.StatusServiceUnavailable || fx.sync.sends() != 0 {
		t.Errorf("%d, %d sends", w.Code, fx.sync.sends())
	}
}

func TestSendLogFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sends")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := OpenSendLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", fi.Mode().Perm())
	}
	id := "<0123456789abcdef0123456789abcdef@pneu.test>"
	rec, fresh, err := l.reserve(id, "personal", "h1", "")
	if err != nil || !fresh {
		t.Fatalf("reserve: %v %v", fresh, err)
	}
	l.record(rec, sendAccepted, "/")
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 || entries[1].Name() != sendLockFile {
		t.Fatalf("files %v", entries)
	}
	for _, e := range entries {
		fi, _ := e.Info()
		if fi.Mode().Perm() != 0o600 || strings.Contains(e.Name(), "pneu.test") {
			t.Errorf("%s: mode %v", e.Name(), fi.Mode().Perm())
		}
	}
	// A record nobody can read is not a free id.
	if err := os.WriteFile(l.path(id), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.reserve(id, "personal", "h1", ""); err == nil {
		t.Error("reserved over an unreadable record")
	}
	// A symlink where the directory should be is refused.
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(dir, link)
	if _, err := OpenSendLog(link); err == nil {
		t.Error("opened a symlinked log")
	}
}

func TestSendLogPrune(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenSendLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ids := map[string]time.Duration{
		"<00000000000000000000000000000001@pneu.test>": SendKeep + time.Hour,   // expired
		"<00000000000000000000000000000002@pneu.test>": SendKeep - time.Hour,   // kept
		"<00000000000000000000000000000003@pneu.test>": 2*SendKeep + time.Hour, // expired, unknown
	}
	for id, age := range ids {
		l.now = func() time.Time { return now.Add(-age) }
		if _, _, err := l.reserve(id, "personal", "h", ""); err != nil {
			t.Fatal(err)
		}
		l.release(id)
	}
	oldTmp := filepath.Join(dir, ".tmp-old")
	newTmp := filepath.Join(dir, ".tmp-new")
	for _, p := range []string{oldTmp, newTmp} {
		os.WriteFile(p, nil, 0o600)
	}
	os.Chtimes(oldTmp, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	l.now = func() time.Time { return now }
	l.Prune()
	for id, age := range ids {
		_, found, _ := l.read(id)
		if found != (age < SendKeep) {
			t.Errorf("%s (age %v): found %v", id, age, found)
		}
	}
	if _, err := os.Stat(oldTmp); err == nil {
		t.Error("stale temp file kept")
	}
	if _, err := os.Stat(newTmp); err != nil {
		t.Error("a write in progress was pruned")
	}
	// reserve prunes on its way past once a day.
	l.now = func() time.Time { return now.Add(SendKeep + 2*time.Hour) }
	if _, _, err := l.reserve("<00000000000000000000000000000004@pneu.test>", "personal", "h", ""); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := l.read("<00000000000000000000000000000002@pneu.test>"); found {
		t.Error("reserve didn't prune")
	}
}

// Prune's check and removal hold the files lock: a reserve that replaces
// an expired record in between waits, and its fresh reservation survives.
func TestSendLogPruneRace(t *testing.T) {
	l, err := OpenSendLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "<00000000000000000000000000000009@pneu.test>"
	now := time.Now()
	l.now = func() time.Time { return now.Add(-SendKeep - time.Hour) }
	rec, _, err := l.reserve(id, "personal", "h", "")
	if err != nil {
		t.Fatal(err)
	}
	l.record(rec, sendRejected, "") // expired, and free
	l.now = func() time.Time { return now }
	l.lastPrune = now // reserve doesn't prune on its own here

	done := make(chan bool)
	l.beforeRemove = func(string) {
		go func() {
			_, fresh, err := l.reserve(id, "personal", "h2", "")
			done <- fresh && err == nil
		}()
		select {
		case <-done:
			t.Error("reserve ran inside Prune's check-and-remove")
		case <-time.After(50 * time.Millisecond):
		}
	}
	l.Prune()
	if !<-done {
		t.Fatal("reserve after the prune failed")
	}
	got, found, err := l.read(id)
	if err != nil || !found || got.Hash != "h2" || got.Result != "" {
		t.Errorf("fresh reservation lost: %+v %v %v", got, found, err)
	}
}

// Retention runs on the last submit: a replay refreshes it on disk.
func TestSendLogReplayRefreshes(t *testing.T) {
	l, err := OpenSendLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "<0000000000000000000000000000000a@pneu.test>"
	now := time.Now()
	l.now = func() time.Time { return now.Add(-SendKeep + time.Hour) }
	rec, _, _ := l.reserve(id, "personal", "h", "")
	l.record(rec, sendUnknown, "")
	l.now = func() time.Time { return now }
	if _, fresh, err := l.reserve(id, "personal", "h", ""); fresh || err != nil {
		t.Fatalf("replay: fresh %v %v", fresh, err)
	}
	l.release(id)
	l.now = func() time.Time { return now.Add(2 * time.Hour) } // past the first submit's 30 days
	l.Prune()
	got, found, _ := l.read(id)
	if !found || !got.Submitted.Equal(now.UTC()) || got.Result != sendUnknown {
		t.Errorf("record %+v found %v", got, found)
	}
}

// A replay whose refresh can't be written still answers from the record,
// and Prune keeps the record and retries the refresh until it lands.
func TestSendLogRefreshFailure(t *testing.T) {
	l, err := OpenSendLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "<0000000000000000000000000000000b@pneu.test>"
	now := time.Now()
	l.now = func() time.Time { return now.Add(-SendKeep + time.Hour) }
	rec, _, _ := l.reserve(id, "personal", "h", "")
	l.record(rec, sendUnknown, "")

	l.now = func() time.Time { return now }
	l.writeErr = func(sendRecord) error { return errors.New("no space left on device") }
	got, fresh, err := l.reserve(id, "personal", "h", "")
	if fresh || err != nil || got.Result != sendUnknown {
		t.Fatalf("replay: %+v fresh %v %v", got, fresh, err)
	}
	l.release(id)

	// Past the old deadline, the write still failing: kept.
	l.now = func() time.Time { return now.Add(2 * time.Hour) }
	l.Prune()
	if _, found, _ := l.read(id); !found {
		t.Fatal("pinned record pruned")
	}
	// The disk recovers: the next pass writes the refresh and unpins.
	l.writeErr = nil
	l.Prune()
	disk, found, _ := l.read(id)
	if !found || !disk.Submitted.Equal(now.UTC()) {
		t.Errorf("refresh not written: %+v", disk)
	}
	if len(l.pinned) != 0 {
		t.Errorf("still pinned: %v", l.pinned)
	}
}

// A refresh that failed after its rename is visible but not durable: the
// retry must write it again rather than take the visible time as done.
func TestSendLogRefreshSyncFailure(t *testing.T) {
	l, err := OpenSendLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := "<0000000000000000000000000000000c@pneu.test>"
	now := time.Now()
	l.now = func() time.Time { return now.Add(-SendKeep + time.Hour) }
	rec, _, _ := l.reserve(id, "personal", "h", "")
	l.record(rec, sendUnknown, "")

	l.now = func() time.Time { return now }
	l.syncErr = func() error { return errors.New("input/output error") }
	if _, fresh, err := l.reserve(id, "personal", "h", ""); fresh || err != nil {
		t.Fatalf("replay: fresh %v %v", fresh, err)
	}
	l.release(id)
	if disk, _, _ := l.read(id); !disk.Submitted.Equal(now.UTC()) {
		t.Fatalf("the rename should have landed: %+v", disk)
	}
	if len(l.pinned) != 1 {
		t.Fatalf("not pinned: %v", l.pinned)
	}

	// Still failing: the retry writes, fails, stays pinned.
	l.Prune()
	if len(l.pinned) != 1 {
		t.Fatalf("unpinned without a durable write: %v", l.pinned)
	}
	// Recovered: one more write, then unpinned.
	writes := 0
	l.syncErr = func() error { writes++; return nil }
	l.Prune()
	if writes == 0 || len(l.pinned) != 0 {
		t.Errorf("writes %d pinned %v", writes, l.pinned)
	}
}

// testID is the nth draft id of a log test.
func testID(n int) string { return fmt.Sprintf("<%032x@pneu.test>", n) }

// A message identical to one sent, or that may have been, is refused for
// 24 hours (docs/phone-compose.md, section 5): A sent, B the same content
// refused, C refused too with A as its blocker (B, refused, wrote nothing
// and blocks nothing), across a reopen of the log; past A's 24 hours both
// go. A refused id stays free: edited, it may go.
func TestSendLogDuplicates(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenSendLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	now := start
	l.now = func() time.Time { return now }
	a, b, c := testID(1), testID(2), testID(3)
	rec, fresh, err := l.reserve(a, "personal", "ha", "same")
	if err != nil || !fresh {
		t.Fatalf("A: %v %v", fresh, err)
	}
	l.record(rec, sendAccepted, "/")
	refused := func(l *SendLog, id, hash string) {
		t.Helper()
		_, fresh, err := l.reserve(id, "personal", hash, "same")
		var dup *errDuplicate
		if fresh || !errors.As(err, &dup) || !dup.At.Equal(start.UTC()) {
			t.Fatalf("%s: fresh %v, %v", id, fresh, err)
		}
		if _, found, _ := l.read(id); found {
			t.Fatalf("%s: a refused id wrote a record", id)
		}
		if l.inFlight[id] {
			t.Fatalf("%s: a refused id kept its lock", id)
		}
	}
	now = start.Add(time.Hour)
	refused(l, b, "hb")
	now = start.Add(2 * time.Hour)
	refused(l, c, "hc")
	refused(l, b, "hb") // unchanged, refused again

	// A new process on the same log builds the same index from disk.
	l2 := reopen(t, l)
	l2.now = func() time.Time { return now }
	refused(l2, b, "hb")
	refused(l2, c, "hc")

	// Edited, B is another message and goes.
	if _, fresh, err := l2.reserve(b, "personal", "hb2", "edited"); err != nil || !fresh {
		t.Fatalf("edited B: %v %v", fresh, err)
	}
	l2.release(b)
	// Past A's 24 hours, C goes: B never became a blocker.
	now = start.Add(dupWindow)
	if _, fresh, err := l2.reserve(c, "personal", "hc", "same"); err != nil || !fresh {
		t.Fatalf("C past A's 24 hours: %v %v", fresh, err)
	}
	l2.release(c)
	// And C, reserved now, blocks the next one in its turn, after a reopen.
	l3 := reopen(t, l2)
	l3.now = func() time.Time { return now.Add(time.Minute) }
	_, _, err = l3.reserve(testID(4), "personal", "hd", "same")
	var dup *errDuplicate
	if !errors.As(err, &dup) || !dup.At.Equal(now.UTC()) {
		t.Fatalf("D behind C: %v", err)
	}
	// No content (a mailto unsubscribe, a record from before) is never matched.
	for _, id := range []string{testID(5), testID(6)} {
		if _, fresh, err := l3.reserve(id, "personal", id, ""); err != nil || !fresh {
			t.Fatalf("no content %s: %v %v", id, fresh, err)
		}
	}
}

// What blocks and what doesn't: a rejected A, or one closed by a settle,
// blocks nothing (now or after a reopen); an unknown A, or a reservation
// with no result, does; an A past 24 hours doesn't; Prune takes out only
// the ids it deletes.
func TestSendLogDuplicateBlockers(t *testing.T) {
	for _, c := range []struct {
		name   string
		result string        // "" leaves the reservation; "closed" settles a rejected one
		replay time.Duration // a replay of A this long after it, which refreshes only Submitted
		age    time.Duration
		blocks bool
	}{
		{"rejected", sendRejected, 0, 0, false},
		{"closed", sendClosed, 0, 0, false},
		{"unknown", sendUnknown, 0, 0, true},
		{"no result", "", 0, 0, true},
		{"no local copy", sendNoCopy, 0, 0, true},
		{"accepted, 23h", sendAccepted, 0, 23 * time.Hour, true},
		{"accepted, 24h", sendAccepted, 0, dupWindow, false},
		// Expiry runs from the reservation, never the last submit.
		{"accepted, replayed at 23h, 24h", sendAccepted, 23 * time.Hour, dupWindow, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			l, err := OpenSendLog(dir)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			l.now = func() time.Time { return start }
			rec, _, err := l.reserve(testID(1), "personal", "h", "same")
			if err != nil {
				t.Fatal(err)
			}
			switch c.result {
			case "":
				l.release(rec.ID)
			case sendClosed:
				l.record(rec, sendRejected, "")
				if _, state, err := l.settle(rec.ID, "personal", "h", nil); state != settleNotSent || err != nil {
					t.Fatalf("settle: %q %v", state, err)
				}
			default:
				l.record(rec, c.result, "/")
			}
			if c.replay > 0 {
				l.now = func() time.Time { return start.Add(c.replay) }
				if got, fresh, err := l.reserve(rec.ID, "personal", "h", "same"); fresh || err != nil || !got.Reserved.Equal(start.UTC()) {
					t.Fatalf("replay: %+v %v %v", got, fresh, err)
				}
				l.release(rec.ID)
				if disk, _, _ := l.read(rec.ID); !disk.Submitted.Equal(start.Add(c.replay).UTC()) {
					t.Fatalf("replay didn't refresh: %+v", disk)
				}
			}
			l.now = func() time.Time { return start.Add(c.age) }
			for _, log := range []string{"open", "reopened"} {
				if log == "reopened" {
					l = reopen(t, l)
					l.now = func() time.Time { return start.Add(c.age) }
				}
				b, fresh, err := l.reserve(testID(2), "personal", "h2", "same")
				if blocked := errors.As(err, new(*errDuplicate)); blocked != c.blocks || fresh == c.blocks {
					t.Errorf("%s: blocked %v (want %v), fresh %v, %v", log, blocked, c.blocks, fresh, err)
				}
				if fresh {
					l.record(b, sendRejected, "")
				}
			}
		})
	}

	// Prune deletes a record past SendKeep and its entry with it, never
	// another id's, though both have one content; a removal that fails
	// leaves the record and its entry.
	for _, fails := range []bool{false, true} {
		dir := t.TempDir()
		l, err := OpenSendLog(dir)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		l.now = func() time.Time { return now.Add(-SendKeep - time.Hour) }
		old, _, _ := l.reserve(testID(1), "personal", "h", "x")
		l.record(old, sendAccepted, "/")
		l.now = func() time.Time { return now }
		// Seeded under one key, as two drafts the log let through 24
		// hours apart would be: only the delete takes the old one out.
		l.dups["x"][testID(2)] = now
		l.dups["x"][testID(1)] = now
		if fails {
			l.beforeRemove = func(string) { os.Chmod(dir, 0o500) }
		}
		l.Prune()
		os.Chmod(dir, 0o700)
		_, found, _ := l.read(testID(1))
		_, kept := l.dups["x"][testID(1)]
		if found != fails || kept != fails {
			t.Errorf("removal fails %v: record kept %v, entry kept %v", fails, found, kept)
		}
		if _, ok := l.dups["x"][testID(2)]; !ok {
			t.Errorf("removal fails %v: Prune took another id's entry", fails)
		}
		l.Close()
	}
}

// The check and the reservation are one step: of many fresh ids with the
// same content at once, one is reserved and every other is a duplicate.
// The first reservation's write waits until every id is in flight (each
// then at the check or queued for it) and finds files held: a write apart
// from the check would let another through.
func TestSendLogDuplicateRace(t *testing.T) {
	l, err := OpenSendLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const n = 16
	var first sync.Once
	var writes atomic.Int32
	l.writeErr = func(sendRecord) error {
		writes.Add(1)
		first.Do(func() {
			waitFor(t, "every id in flight", func() bool {
				l.mu.Lock()
				defer l.mu.Unlock()
				return len(l.inFlight) == n
			})
			if l.files.TryLock() {
				l.files.Unlock()
				t.Error("the reservation was written apart from its check")
			}
		})
		return nil
	}
	go_ := make(chan struct{})
	var wg sync.WaitGroup
	var fresh, dups atomic.Int32
	for i := range n {
		wg.Go(func() {
			<-go_
			_, ok, err := l.reserve(testID(100+i), "personal", "h", "same")
			switch {
			case ok && err == nil:
				fresh.Add(1)
			case !ok && errors.As(err, new(*errDuplicate)):
				dups.Add(1)
			default:
				t.Errorf("%d: fresh %v, %v", i, ok, err)
			}
		})
	}
	close(go_)
	wg.Wait()
	if fresh.Load() != 1 || dups.Load() != n-1 || writes.Load() != 1 {
		t.Errorf("%d reserved, %d duplicates, %d writes", fresh.Load(), dups.Load(), writes.Load())
	}
}

// waitFor spins until cond holds: a barrier on state another goroutine
// sets, failing after 5 seconds rather than hanging.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		runtime.Gosched()
	}
}

// Settling answers every row of docs/phone-compose.md's table from the
// record as it stands, never by sending; an id with nothing sent under it
// (no record, or a rejected one) is written closed, which reserve then
// treats as a found record, never free.
func TestSendLogSettle(t *testing.T) {
	l, err := OpenSendLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id := 0
	reserved := func(result string) string {
		id++
		rec, fresh, err := l.reserve(testID(id), "personal", "h", "")
		if err != nil || !fresh {
			t.Fatal(fresh, err)
		}
		switch result {
		case "in flight":
		case "":
			l.release(rec.ID)
		default:
			l.record(rec, result, "/t/personal/0001")
		}
		return rec.ID
	}
	cases := []struct {
		name, id, account, hash, want, dest string
	}{
		{"in flight", reserved("in flight"), "personal", "h", settleSending, ""},
		{"another hash", reserved(sendAccepted), "personal", "h2", settleChanged, ""},
		{"another account", reserved(sendUnknown), "work", "h", settleChanged, ""},
		{"accepted", reserved(sendAccepted), "personal", "h", settleSent, "/t/personal/0001"},
		{"no local copy", reserved(sendNoCopy), "personal", "h", settleNoCopy, ""},
		{"unknown", reserved(sendUnknown), "personal", "h", settleMaybe, ""},
		{"no result", reserved(""), "personal", "h", settleMaybe, ""},
		{"nothing", testID(99), "personal", "h", settleNotSent, ""},
		{"rejected", reserved(sendRejected), "personal", "h", settleNotSent, ""},
		{"rejected, another hash", reserved(sendRejected), "personal", "h2", settleNotSent, ""},
		// A form that didn't prepare (hash ""): it matches nothing that
		// may have gone out, and closes only what nothing went out under.
		{"no form, accepted", reserved(sendAccepted), "personal", "", settleChanged, ""},
		{"no form, no local copy", reserved(sendNoCopy), "personal", "", settleChanged, ""},
		{"no form, unknown", reserved(sendUnknown), "personal", "", settleChanged, ""},
		{"no form, no result", reserved(""), "personal", "", settleChanged, ""},
		{"no form, nothing", testID(98), "personal", "", settleNotSent, ""},
		{"no form, rejected", reserved(sendRejected), "personal", "", settleNotSent, ""},
	}
	for _, c := range cases {
		ran := 0
		then := func() error { ran++; return nil }
		rec, state, err := l.settle(c.id, c.account, c.hash, then)
		if err != nil || state != c.want || (c.want == settleSent && rec.Dest != c.dest) {
			t.Errorf("%s: %q %+v %v", c.name, state, rec, err)
		}
		// The move runs for not-sent alone, once.
		if want := map[bool]int{true: 1}[c.want == settleNotSent]; ran != want {
			t.Errorf("%s: the move ran %d times", c.name, ran)
		}
		if c.want != settleNotSent {
			continue
		}
		disk, found, _ := l.read(c.id)
		if !found || disk.Result != sendClosed || disk.Submitted.IsZero() {
			t.Errorf("%s: not closed: %+v", c.name, disk)
		}
		if want := map[bool]string{true: noForm, false: c.hash}[c.hash == ""]; disk.Hash != want {
			t.Errorf("%s: closed with hash %q", c.name, disk.Hash)
		}
		// Settled again: not-sent, whatever the hash, nothing written, and
		// the move runs again.
		before, _ := os.ReadFile(l.path(c.id))
		for _, h := range []string{"h3", ""} {
			ran = 0
			if _, state, err := l.settle(c.id, c.account, h, then); state != settleNotSent || err != nil || ran != 1 {
				t.Errorf("%s: settled again with %q: %q %v, moved %d", c.name, h, state, err, ran)
			}
		}
		if after, _ := os.ReadFile(l.path(c.id)); !bytes.Equal(before, after) {
			t.Errorf("%s: a settle wrote over a closed record", c.name)
		}
		// A late send of the id finds it closed, never free.
		got, fresh, err := l.reserve(c.id, c.account, c.hash, "")
		if fresh || err != nil || got.Result != sendClosed {
			t.Errorf("%s: reserve after the settle: %+v %v %v", c.name, got, fresh, err)
		}
		l.release(c.id)
	}
	if l.inFlight[cases[0].id] != true || len(l.inFlight) != 1 {
		t.Errorf("settle left locks: %v", l.inFlight)
	}
	// The move runs holding the id, not files; one that fails is no
	// answer, the record stays closed and the id is let go, and the next
	// settle answers not-sent and moves again.
	moving := testID(97)
	var heldThen, filesThen bool
	failMove := func() error {
		l.mu.Lock()
		heldThen = l.inFlight[moving]
		l.mu.Unlock()
		if l.files.TryLock() {
			l.files.Unlock()
		} else {
			filesThen = true
		}
		return errors.New("no space left on device")
	}
	if _, state, err := l.settle(moving, "personal", "h", failMove); err == nil || state != "" {
		t.Errorf("a failed move answered %q %v", state, err)
	}
	if !heldThen || filesThen {
		t.Errorf("the move ran with the id held %v, files held %v", heldThen, filesThen)
	}
	if disk, found, _ := l.read(moving); !found || disk.Result != sendClosed {
		t.Errorf("after a failed move: %+v", disk)
	}
	ran := 0
	if _, state, err := l.settle(moving, "personal", "h", func() error { ran++; return nil }); state != settleNotSent || err != nil || ran != 1 {
		t.Errorf("after a failed move, settled again: %q %v, moved %d", state, err, ran)
	}
	if l.inFlight[moving] {
		t.Error("a failed move kept the id")
	}
	// A record nobody can read is no answer, and is left as it was.
	bad := testID(200)
	if err := os.WriteFile(l.path(bad), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.settle(bad, "personal", "h", nil); err == nil {
		t.Error("settled over an unreadable record")
	}
	if b, _ := os.ReadFile(l.path(bad)); string(b) != "{" {
		t.Error("an unreadable record was written over")
	}
	// A closed record can't be written: no answer, and the id stays free.
	l.writeErr = func(sendRecord) error { return errors.New("no space left on device") }
	if _, _, err := l.settle(testID(201), "personal", "h", nil); err == nil {
		t.Error("not-sent without a closed record")
	}
	l.writeErr = nil
	if _, fresh, err := l.reserve(testID(201), "personal", "h", ""); !fresh || err != nil {
		t.Errorf("after a failed settle: fresh %v, %v", fresh, err)
	}
	l.release(testID(201))
	// Written but not durable (the directory's sync failed): no answer,
	// and the id is closed as a read now finds it.
	l.syncErr = func() error { return errors.New("input/output error") }
	if _, _, err := l.settle(testID(202), "personal", "h", nil); err == nil {
		t.Error("not-sent on a record that may not survive")
	}
	l.syncErr = nil
	if got, fresh, err := l.reserve(testID(202), "personal", "h", ""); fresh || err != nil || got.Result != sendClosed {
		t.Errorf("after a settle that landed: %+v %v %v", got, fresh, err)
	}
	l.release(testID(202))

	// A settle and a send of one id at once: whichever takes the id first
	// decides, and the other, arriving during its write, is answered at
	// once without writing. The settle first: it holds the id and files
	// as it writes closed, the send is in flight, and the record is closed.
	l.writeErr = nil
	held := func(id string) bool {
		if l.files.TryLock() {
			l.files.Unlock()
			return false
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.inFlight[id]
	}
	id = 400
	settleFirst := testID(id)
	var sendErr error
	var sendFresh bool
	l.writeErr = func(rec sendRecord) error {
		l.writeErr = nil
		if rec.Result != sendClosed || !held(settleFirst) {
			t.Errorf("the settle's write: %+v, id and files held %v", rec, held(settleFirst))
			return nil
		}
		_, sendFresh, sendErr = l.reserve(settleFirst, "personal", "h", "")
		return nil
	}
	if _, state, err := l.settle(settleFirst, "personal", "h", nil); state != settleNotSent || err != nil {
		t.Errorf("settle first: %q %v", state, err)
	}
	if sendFresh || !errors.Is(sendErr, errInFlight) {
		t.Errorf("settle first, the send: fresh %v, %v", sendFresh, sendErr)
	}
	if disk, found, _ := l.read(settleFirst); !found || disk.Result != sendClosed {
		t.Errorf("settle first: %+v", disk)
	}
	// The send first: it holds the id and files as it writes its
	// reservation, the settle answers sending, and the record is the send's.
	sendFirst := testID(id + 1)
	var state string
	var settleErr error
	settled := make(chan struct{})
	l.writeErr = func(rec sendRecord) error {
		l.writeErr = nil
		if rec.Result != "" || !held(sendFirst) {
			t.Errorf("the reservation's write: %+v, id and files held %v", rec, held(sendFirst))
		}
		// Apart, so a settle that waited on the write fails, not hangs.
		go func() { _, state, settleErr = l.settle(sendFirst, "personal", "h", nil); close(settled) }()
		select {
		case <-settled:
		case <-time.After(5 * time.Second):
			t.Error("the settle waited on the reservation's write")
		}
		return nil
	}
	rec, fresh, err := l.reserve(sendFirst, "personal", "h", "")
	<-settled
	if !fresh || err != nil {
		t.Fatalf("send first: fresh %v, %v", fresh, err)
	}
	if state != settleSending || settleErr != nil {
		t.Errorf("send first, the settle: %q %v", state, settleErr)
	}
	if err := l.record(rec, sendAccepted, "/"); err != nil {
		t.Fatal(err)
	}
	if disk, found, _ := l.read(sendFirst); !found || disk.Result != sendAccepted {
		t.Errorf("send first: %+v", disk)
	}
	if _, state, err := l.settle(sendFirst, "personal", "h", nil); state != settleSent || err != nil {
		t.Errorf("send first, settled after: %q %v", state, err)
	}
}

// One SendLog on a directory at a time: its lock is taken before Prune and
// the index, a second open is refused and touches nothing, and Close lets
// the next one in. A symlink where the lock goes is refused.
func TestSendLogLock(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenSendLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, ".tmp-stale")
	if err := os.WriteFile(stale, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(stale, old, old)
	if l2, err := OpenSendLog(dir); err == nil || !strings.Contains(err.Error(), "held by another pneu") {
		t.Fatalf("a second log on the directory: %v", err)
	} else if l2 != nil {
		t.Fatal("a log with an error")
	}
	if !exists(stale) {
		t.Error("a refused open pruned")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l2, err := OpenSendLog(dir)
	if err != nil {
		t.Fatalf("after Close: %v", err)
	}
	if exists(stale) {
		t.Error("the open that holds the lock didn't prune")
	}
	// The closed log writes nothing and removes nothing: the directory is
	// the next one's.
	if _, fresh, err := l.reserve(testID(1), "personal", "h", ""); fresh || !errors.Is(err, errLogClosed) {
		t.Errorf("reserve through a closed log: %v %v", fresh, err)
	}
	if exists(l.path(testID(1))) {
		t.Error("a closed log wrote a record")
	}
	expired, _, _ := l2.reserve(testID(2), "personal", "h", "")
	l2.record(expired, sendAccepted, "/")
	l.now = func() time.Time { return time.Now().Add(SendKeep + time.Hour) }
	l.Prune()
	if !exists(l2.path(testID(2))) {
		t.Error("a closed log pruned")
	}
	l2.Close()

	other := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, sendLockFile), filepath.Join(other, sendLockFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSendLog(other); err == nil {
		t.Error("took a symlinked lock")
	}
}

// A record the index can't read at open leaves the log unsure: every fresh
// reservation, and every settle that would close an id, is refused, while
// an id with a readable record is answered from it. The log line names the
// file and a fixed category, never the error's words. A record from
// before content (none) is read as it always was.
func TestSendLogUnsure(t *testing.T) {
	for _, c := range []struct {
		name, why string
		plant     func(t *testing.T, path string)
	}{
		{"malformed", "malformed", func(t *testing.T, path string) { os.WriteFile(path, []byte(`{"id":`), 0o600) }},
		{"another id", "malformed", func(t *testing.T, path string) {
			os.WriteFile(path, []byte(`{"id":"`+testID(77)+`","account":"personal","hash":"h"}`), 0o600)
		}},
		{"unreadable", "unreadable", func(t *testing.T, path string) {
			os.WriteFile(path, []byte(`{}`), 0o000)
			if _, err := os.ReadFile(path); err == nil {
				t.Skip("a 0000 file reads (root)")
			}
		}},
		{"not a file", "not a regular file", func(t *testing.T, path string) { os.Mkdir(path, 0o700) }},
		// Parsed, but without a field every write sets, or with a result
		// that isn't one: its reservation could be inside the window.
		{"no reservation", "malformed", plantRecord(testID(9), `"account":"personal","hash":"h","submitted":"%[1]s"`)},
		{"a null reservation", "malformed", plantRecord(testID(9), `"account":"personal","hash":"h","reserved":null,"submitted":"%[1]s"`)},
		{"no submit", "malformed", plantRecord(testID(9), `"account":"personal","hash":"h","reserved":"%[1]s"`)},
		{"no account", "malformed", plantRecord(testID(9), `"hash":"h","reserved":"%[1]s","submitted":"%[1]s"`)},
		{"no hash", "malformed", plantRecord(testID(9), `"account":"personal","reserved":"%[1]s","submitted":"%[1]s"`)},
		{"another result", "malformed", plantRecord(testID(9), `"account":"personal","hash":"h","reserved":"%[1]s","submitted":"%[1]s","result":"sent"`)},
		// Past SendKeep by its file's time: open reads it before Prune,
		// which keeps it.
		{"malformed and old", "malformed", func(t *testing.T, path string) {
			os.WriteFile(path, []byte(`{"id":`), 0o600)
			old := time.Now().Add(-SendKeep - 24*time.Hour)
			os.Chtimes(path, old, old)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			l, err := OpenSendLog(dir)
			if err != nil {
				t.Fatal(err)
			}
			a, _, _ := l.reserve(testID(1), "personal", "ha", "same")
			l.record(a, sendAccepted, "/")
			legacy, _, _ := l.reserve(testID(2), "personal", "hl", "")
			l.record(legacy, sendUnknown, "")
			rejected, _, _ := l.reserve(testID(5), "personal", "h5", "")
			l.record(rejected, sendRejected, "")
			bad := l.path(testID(9))
			c.plant(t, bad)
			l.Close()

			var logs strings.Builder
			log.SetOutput(&logs)
			l, err = OpenSendLog(dir)
			log.SetOutput(os.Stderr)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			want := "send log index: " + filepath.Base(bad) + ": " + c.why + "; fresh sends refused\n"
			if !l.unsure || !strings.HasSuffix(logs.String(), want) || strings.Count(logs.String(), "\n") != 1 {
				t.Errorf("unsure %v, log %q", l.unsure, logs.String())
			}
			for _, content := range []string{"other", ""} {
				if _, fresh, err := l.reserve(testID(3), "personal", "h3", content); fresh || !errors.Is(err, errUnsure) {
					t.Errorf("fresh %q: %v %v", content, fresh, err)
				}
				if _, found, _ := l.read(testID(3)); found || l.inFlight[testID(3)] {
					t.Error("a refused reservation wrote or kept its id")
				}
			}
			if _, _, err := l.settle(testID(4), "personal", "h4", nil); !errors.Is(err, errUnsure) {
				t.Errorf("settle of nothing: %v", err)
			}
			if _, found, _ := l.read(testID(4)); found {
				t.Error("an unsure settle closed an id")
			}
			// A rejected id is free only on a sure log: neither retried
			// nor closed, and its record stays as it was.
			if _, fresh, err := l.reserve(testID(5), "personal", "h5", ""); fresh || !errors.Is(err, errUnsure) {
				t.Errorf("retry of a rejected id: %v %v", fresh, err)
			}
			if _, _, err := l.settle(testID(5), "personal", "h5", nil); !errors.Is(err, errUnsure) {
				t.Errorf("settle of a rejected id: %v", err)
			}
			if got, _, _ := l.read(testID(5)); got.Result != sendRejected || l.inFlight[testID(5)] {
				t.Errorf("the rejected id after: %+v, in flight %v", got, l.inFlight[testID(5)])
			}
			if !exists(bad) {
				t.Error("the record that made the log unsure was removed")
			}
			// Repeats are answered from their records.
			if got, fresh, err := l.reserve(testID(1), "personal", "ha", "same"); fresh || err != nil || got.Result != sendAccepted {
				t.Errorf("replay: %+v %v %v", got, fresh, err)
			}
			l.release(testID(1))
			if _, state, err := l.settle(testID(2), "personal", "hl", nil); state != settleMaybe || err != nil {
				t.Errorf("settle of the legacy record: %q %v", state, err)
			}
		})
	}
	// Legacy records alone, from an hour ago: sure, and kept across the
	// reopen's Prune.
	dir := t.TempDir()
	l, err := OpenSendLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	plantRecord(testID(1), `"account":"personal","hash":"h","reserved":"%[1]s","submitted":"%[1]s","result":"accepted"`)(t, l.path(testID(1)))
	l = reopen(t, l)
	if _, fresh, err := l.reserve(testID(2), "personal", "h2", "x"); l.unsure || !fresh || err != nil {
		t.Errorf("legacy: unsure %v, %v %v", l.unsure, fresh, err)
	}
	if got, found, err := l.read(testID(1)); !found || err != nil || got.Result != sendAccepted {
		t.Errorf("legacy after the reopen: %+v %v %v", got, found, err)
	}
}

// plantRecord writes id's record at the path it is given: fields, with
// %[1]s an hour ago.
func plantRecord(id, fields string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		at := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
		if err := os.WriteFile(path, []byte(`{"id":"`+id+`",`+fmt.Sprintf(fields, at)+`}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The index follows the disk whenever a write's rename landed, durable or
// not, before a reopen and after it: a reservation whose directory sync
// failed blocks its duplicate (it is on disk with no result), one that
// never landed blocks nothing; a rejection whose sync failed frees the
// content, one that never landed doesn't.
func TestSendLogWriteLanding(t *testing.T) {
	fail := errors.New("input/output error")
	for _, c := range []struct {
		name   string
		before func(l *SendLog) // the fault, set before the write under test
		reject bool             // the write under test is A's rejection, not its reservation
		blocks bool
	}{
		{"reservation, after the rename", func(l *SendLog) { l.syncErr = func() error { return fail } }, false, true},
		{"reservation, before the rename", func(l *SendLog) { l.writeErr = func(sendRecord) error { return fail } }, false, false},
		{"rejection, after the rename", func(l *SendLog) { l.syncErr = func() error { return fail } }, true, false},
		{"rejection, before the rename", func(l *SendLog) { l.writeErr = func(sendRecord) error { return fail } }, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, err := OpenSendLog(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if c.reject {
				a, fresh, err := l.reserve(testID(1), "personal", "ha", "same")
				if !fresh || err != nil {
					t.Fatal(fresh, err)
				}
				c.before(l)
				if err := l.record(a, sendRejected, ""); err == nil {
					t.Fatal("the fault didn't fail the rejection")
				}
			} else {
				c.before(l)
				if _, fresh, err := l.reserve(testID(1), "personal", "ha", "same"); fresh || err == nil {
					t.Fatalf("the fault didn't fail the reservation: %v %v", fresh, err)
				}
			}
			l.writeErr, l.syncErr = nil, nil
			for _, when := range []string{"before a reopen", "after it"} {
				if when == "after it" {
					l = reopen(t, l)
				}
				b, fresh, err := l.reserve(testID(2), "personal", "hb", "same")
				if blocked := errors.As(err, new(*errDuplicate)); blocked != c.blocks || fresh == c.blocks {
					t.Errorf("%s: B blocked %v (want %v), fresh %v, %v", when, blocked, c.blocks, fresh, err)
				}
				if fresh {
					l.record(b, sendRejected, "")
				}
			}
		})
	}
	// A rejected id reused with other content leaves nothing under its
	// old content.
	l, err := OpenSendLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, _, _ := l.reserve(testID(1), "personal", "ha", "first")
	l.syncErr = func() error { return fail }
	l.record(a, sendRejected, "")
	l.syncErr = nil
	if _, fresh, err := l.reserve(testID(1), "personal", "ha2", "second"); !fresh || err != nil {
		t.Fatal(fresh, err)
	}
	if ids := l.dups["first"]; len(ids) != 0 {
		t.Errorf("the old content kept %v", ids)
	}
}

// Prune never deletes the record of an id in flight or pinned, nor one it
// can't read, whoever holds it: an unreadable one is kept and the log is
// unsure from then on, so a reopen finds it too.
func TestSendLogPruneProtected(t *testing.T) {
	l, err := OpenSendLog(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	l.now = func() time.Time { return now.Add(-SendKeep - 24*time.Hour) }
	pinned, busy, free := testID(1), testID(2), testID(3)
	for _, id := range []string{pinned, busy, free} {
		rec, _, err := l.reserve(id, "personal", "h", "")
		if err != nil {
			t.Fatal(err)
		}
		l.record(rec, sendAccepted, "/")
	}
	l.now = func() time.Time { return now }
	l.pinned[pinned] = now
	l.inFlight[busy] = true
	l.Prune()
	if !exists(l.path(pinned)) || !exists(l.path(busy)) {
		t.Error("Prune deleted a protected record")
	}
	if exists(l.path(free)) {
		t.Error("Prune kept an old record no one holds")
	}
	if l.unsure {
		t.Fatal("unsure before any unreadable record")
	}

	old := now.Add(-SendKeep - 24*time.Hour)
	bad := l.path(testID(4))
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(bad, old, old)
	var logs strings.Builder
	log.SetOutput(&logs)
	l.Prune()
	l.Prune()
	log.SetOutput(os.Stderr)
	want := "send log prune: " + filepath.Base(bad) + ": kept, unreadable; fresh sends refused\n"
	if !exists(bad) || !l.unsure || !strings.HasSuffix(logs.String(), want) || strings.Count(logs.String(), "\n") != 1 {
		t.Errorf("an old unreadable record: kept %v, unsure %v, log %q", exists(bad), l.unsure, logs.String())
	}
	if _, fresh, err := l.reserve(testID(5), "personal", "h", ""); fresh || !errors.Is(err, errUnsure) {
		t.Errorf("after: %v %v", fresh, err)
	}
	delete(l.inFlight, busy)
	if l = reopen(t, l); !l.unsure || !exists(bad) {
		t.Errorf("reopened: unsure %v, kept %v", l.unsure, exists(bad))
	}
}

// An id taken between Prune's check and its removal keeps its record:
// the removal rechecks holding mu, so the reserve that took it, waiting
// for files, finds the old record and answers from it, never fresh.
func TestSendLogPruneRecheck(t *testing.T) {
	for _, taker := range []string{"reserve", "settle"} {
		t.Run(taker, func(t *testing.T) {
			l, err := OpenSendLog(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			id := testID(1)
			now := time.Now()
			l.now = func() time.Time { return now.Add(-SendKeep - time.Hour) }
			rec, _, err := l.reserve(id, "personal", "h", "")
			if err != nil {
				t.Fatal(err)
			}
			l.record(rec, sendAccepted, "/")
			l.now = func() time.Time { return now }
			l.lastPrune = now
			type answer struct {
				rec   sendRecord
				fresh bool
				state string
				err   error
			}
			done := make(chan answer, 1)
			l.beforeRemove = func(string) {
				go func() {
					var a answer
					if taker == "reserve" {
						a.rec, a.fresh, a.err = l.reserve(id, "personal", "h", "")
					} else {
						a.rec, a.state, a.err = l.settle(id, "personal", "h", nil)
					}
					done <- a
				}()
				waitFor(t, "the id in flight", func() bool {
					l.mu.Lock()
					defer l.mu.Unlock()
					return l.inFlight[id]
				})
			}
			l.Prune()
			a := <-done
			switch {
			case !exists(l.path(id)):
				t.Error("Prune removed the record of an id taken during its check")
			case taker == "reserve" && (a.fresh || a.err != nil || a.rec.Result != sendAccepted):
				t.Errorf("reserve: %+v %v %v", a.rec, a.fresh, a.err)
			case taker == "settle" && (a.state != settleSent || a.err != nil):
				t.Errorf("settle: %q %v", a.state, a.err)
			}
		})
	}
}
