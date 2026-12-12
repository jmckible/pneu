package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/testmail"
)

// An action writes its whole transition to every message named that the
// account holds; its undo reverses only what it changed: archiving a
// thread with one message already out of the inbox (a sent reply) and
// undoing leaves that one out; trash's inbox and trash go back each to
// the messages they changed; an id the account doesn't hold is neither
// written nor undone, so it is untouched when it turns up later.
func TestTagUndoRestoresWhatChanged(t *testing.T) {
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	p.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID(kitchen1)) // archived before, or sent
	missing := "not-yet@delgadobuild.example"
	ids := esc(kitchen1, kitchen2, missing)

	resp := tagOK(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	both := strings.Fields(esc(kitchen1, kitchen2))
	if !slices.Equal(resp.IDs, both) || fmt.Sprint(resp.Groups) != fmt.Sprint([]tagGroupView{{[]string{"-inbox"}, both}}) {
		t.Fatalf("archive wrote %+v", resp)
	}
	if got := f.sync.noted("personal"); !slices.Equal(got, []string{kitchen1, kitchen2}) {
		t.Fatalf("NoteWrite %q", got)
	}
	// The missing message arrives, out of the inbox.
	addReply(t, p, kitchen2, missing)
	p.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID(missing))
	undo := tagOK(t, f.s, form("action", "undo", "id", resp.ID))
	if !slices.Equal(undo.IDs, strings.Fields(esc(kitchen2))) || !slices.Equal(undo.Changes, []string{"+inbox"}) {
		t.Fatalf("undo %+v", undo)
	}
	if has(t, p, kitchen1, "inbox") || !has(t, p, kitchen2, "inbox") || has(t, p, missing, "inbox") {
		t.Fatalf("after undo: %v %v %v", tagsOf(t, p, kitchen1), tagsOf(t, p, kitchen2), tagsOf(t, p, missing))
	}

	// Trash: the whole move on both, noted whole; its undo takes trash off
	// both and puts the inbox back only on the one it took it from.
	before := len(f.sync.noted("personal"))
	resp = tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1, kitchen2), "action", "trash"))
	if fmt.Sprint(resp.Groups) != fmt.Sprint([]tagGroupView{{[]string{"+trash", "-inbox", "-spam"}, both}}) {
		t.Fatalf("trash groups %+v", resp.Groups)
	}
	f.sync.mu.Lock()
	calls := slices.Clone(f.sync.noteChanges["personal"])
	f.sync.mu.Unlock()
	if got := f.sync.noted("personal")[before:]; !slices.Equal(got, []string{kitchen1, kitchen2}) || fmt.Sprint(calls[len(calls)-1]) != "[+trash -inbox -spam]" {
		t.Fatalf("NoteWrite %q %q", got, calls)
	}
	u := tagOK(t, f.s, form("action", "undo", "id", resp.ID))
	want := []tagGroupView{{[]string{"-trash"}, strings.Fields(esc(kitchen1))}, {[]string{"-trash", "+inbox"}, strings.Fields(esc(kitchen2))}}
	if fmt.Sprint(u.Groups) != fmt.Sprint(want) {
		t.Fatalf("trash's undo groups %+v", u.Groups)
	}
	if t1, t2 := tagsOf(t, p, kitchen1), tagsOf(t, p, kitchen2); slices.Contains(t1, "inbox") || slices.Contains(t1, "trash") ||
		!slices.Contains(t2, "inbox") || slices.Contains(t2, "trash") {
		t.Fatalf("after trash's undo: %v %v", t1, t2)
	}

	// Unread on a read and an unread message: only the read one changes,
	// and only it is read again after the undo.
	if has(t, p, kitchen1, "unread") || !has(t, p, kitchen2, "unread") {
		t.Fatal("fixture: kitchen1 read, kitchen2 unread")
	}
	resp = tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1, kitchen2), "action", "unread"))
	tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen2), "action", "read")) // kitchen2 read since, elsewhere
	if u := tagOK(t, f.s, form("action", "undo", "id", resp.ID)); !slices.Equal(u.IDs, strings.Fields(esc(kitchen1))) {
		t.Fatalf("unread's undo restored %v", u.IDs)
	}
	if has(t, p, kitchen1, "unread") || has(t, p, kitchen2, "unread") {
		t.Fatalf("unread's undo: %v %v", tagsOf(t, p, kitchen1), tagsOf(t, p, kitchen2))
	}

	// Nothing to change: ok, no write, no undo entry, no view.
	c := f.s.Hub.Subscribe()
	defer f.s.Hub.unsubscribe(c)
	ring := len(f.s.undo.entries)
	none := tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1, missing), "action", "archive"))
	if none.ID != "" || len(none.IDs) != 0 || len(f.s.undo.entries) != ring || len(viewEvents(t, c)) != 0 {
		t.Fatalf("no-op archive %+v", none)
	}
}

// Trash and spam never coexist (D1): trash from Spam takes spam off, and
// its undo puts the message back in Spam, not the inbox; spam from Trash
// likewise. A spam on mail another writer trashed since the page rendered
// still leaves one mailbox.
func TestTagMailboxMoves(t *testing.T) {
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	p.Notmuch(t, "tag", "+spam", "-inbox", "--", testmail.QuoteID(kitchen1))
	resp := tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1), "action", "trash"))
	if got := tagsOf(t, p, kitchen1); !slices.Contains(got, "trash") || slices.Contains(got, "spam") || slices.Contains(got, "inbox") {
		t.Fatalf("trash from spam: %v", got)
	}
	u := tagOK(t, f.s, form("action", "undo", "id", resp.ID))
	if got := tagsOf(t, p, kitchen1); slices.Contains(got, "trash") || !slices.Contains(got, "spam") || slices.Contains(got, "inbox") ||
		fmt.Sprint(u.Groups) != fmt.Sprint([]tagGroupView{{[]string{"-trash", "+spam"}, strings.Fields(esc(kitchen1))}}) {
		t.Fatalf("trash from spam undone: %v %+v", got, u.Groups)
	}
	p.Notmuch(t, "tag", "-spam", "+trash", "--", testmail.QuoteID(kitchen1))
	resp = tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1), "action", "spam"))
	if got := tagsOf(t, p, kitchen1); slices.Contains(got, "trash") || !slices.Contains(got, "spam") {
		t.Fatalf("spam from trash: %v", got)
	}
	tagOK(t, f.s, form("action", "undo", "id", resp.ID))
	if got := tagsOf(t, p, kitchen1); !slices.Contains(got, "trash") || slices.Contains(got, "spam") {
		t.Fatalf("spam from trash undone: %v", got)
	}
	// kitchen2, rendered in the inbox, trashed by another writer since:
	// spam leaves it in Spam alone.
	p.Notmuch(t, "tag", "+trash", "-inbox", "--", testmail.QuoteID(kitchen2))
	tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen2), "action", "spam"))
	if got := tagsOf(t, p, kitchen2); slices.Contains(got, "trash") || slices.Contains(got, "inbox") || !slices.Contains(got, "spam") {
		t.Fatalf("spam over a trashed message: %v", got)
	}
}

// Star and unstar reach the messages a page rendered in Spam and Trash:
// lookups on the page's own ids leave nothing out for exclude_tags.
func TestTagStarInTrash(t *testing.T) {
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	for _, id := range []string{kitchen1, kitchen2} {
		p.Notmuch(t, "tag", "+trash", "-inbox", "-flagged", "--", testmail.QuoteID(id))
	}
	r := find(t, rows(t, f.s, "/trash"), "Kitchen quote")
	resp := tagOK(t, f.s, form("account", "personal", "ids", esc(r.MsgIDs...), "action", "star"))
	if !slices.Equal(resp.IDs, strings.Fields(esc(kitchen2))) || !has(t, p, kitchen2, "flagged") {
		t.Fatalf("star in trash %+v", resp)
	}
	p.Notmuch(t, "tag", "+flagged", "--", testmail.QuoteID(kitchen1))
	resp = tagOK(t, f.s, form("account", "personal", "ids", esc(r.ThreadIDs...), "action", "unstar"))
	if got := slices.Sorted(slices.Values(resp.IDs)); !slices.Equal(got, strings.Fields(esc(kitchen1, kitchen2))) ||
		has(t, p, kitchen1, "flagged") || has(t, p, kitchen2, "flagged") {
		t.Fatalf("unstar in trash %+v", resp)
	}
	if !has(t, p, kitchen1, "trash") || has(t, p, kitchen1, "inbox") {
		t.Fatal("unstar moved the mail")
	}
}

// fakeNotmuch puts a wrapper in front of notmuch. With dir/before, the
// next `tag --batch` lets another writer's `notmuch tag` (its args in the
// file) land first; with dir/revert, the next one succeeds and then
// another writer's (its args in the file) lands right after it, and with
// dir/blind as well, reads fail from then on. With a number in dir/prefix, the next `tag --batch`
// writes that many of its lines and fails (another writer's args in
// dir/after landing before it fails); with dir/blind present as well,
// every read (search, show) after that failure fails too, until
// dir/blinded is removed.
func fakeNotmuch(t *testing.T) string {
	t.Helper()
	real, err := exec.LookPath(notmuch.Binary)
	if err != nil {
		t.Skip("no notmuch")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "notmuch")
	body := `#!/bin/sh
d=` + dir + `
real=` + real + `
if [ "$1" = tag ] && [ -f "$d/before" ]; then
	"$real" tag $(cat "$d/before"); rm -f "$d/before"
fi
if [ "$1" = tag ] && [ -f "$d/revert" ]; then
	"$real" "$@"; st=$?
	"$real" tag $(cat "$d/revert"); rm -f "$d/revert"
	[ -f "$d/blind" ] && touch "$d/blinded"
	exit $st
fi
if [ "$1" = tag ] && [ -f "$d/prefix" ]; then
	n=$(cat "$d/prefix"); rm -f "$d/prefix"
	head -n "$n" | "$real" "$@"
	if [ -f "$d/after" ]; then "$real" tag $(cat "$d/after"); rm -f "$d/after"; fi
	[ -f "$d/blind" ] && touch "$d/blinded"
	echo "fake: failed after $n lines" >&2
	exit 1
fi
if { [ "$1" = search ] || [ "$1" = show ]; } && [ -f "$d/blinded" ]; then
	echo "fake: can't read" >&2
	exit 1
fi
exec "$real" "$@"
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	saved := notmuch.Binary
	notmuch.Binary = script
	t.Cleanup(func() { notmuch.Binary = saved })
	return dir
}

// failedTag posts f and decodes the failure.
func failedTag(t *testing.T, s http.Handler, f url.Values) (int, tagError) {
	t.Helper()
	w := post(s, f)
	var e tagError
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Code, e
}

// tagFixtureFake is a tag fixture behind fakeNotmuch, with set writing
// its control files and c the view events.
func tagFixtureFake(t *testing.T) (tagFixture, func(name, v string), chan []byte) {
	f := newTagFixture(t)
	d := fakeNotmuch(t)
	set := func(name, v string) {
		if err := os.WriteFile(filepath.Join(d, name), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	c := f.s.Hub.Subscribe()
	t.Cleanup(func() { f.s.Hub.unsubscribe(c) })
	return f, set, c
}

// A run that fails having committed nothing is a plain failure, recorded
// nowhere. One that committed part of its batch, or whose read-back
// fails, is uncertain: nothing recorded (no undo entry, no NoteWrite),
// an unnamed view, a push, and an answer that is never "locked"; a later
// z does nothing for it.
func TestTagFailedWriteUncertain(t *testing.T) {
	f, set, c := tagFixtureFake(t)
	p := f.env.Account(t, "personal")
	ids := esc(kitchen1, kitchen2)

	set("prefix", "0")
	code, e := failedTag(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	if code != http.StatusInternalServerError || e.Error != "notmuch failed" || len(f.s.undo.entries) != 0 || len(viewEvents(t, c)) != 0 ||
		len(f.sync.noted("personal")) != 0 || f.sync.count("personal") != 0 {
		t.Fatalf("nothing landed: %d %+v", code, e)
	}

	set("prefix", "1")
	code, e = failedTag(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	if code != http.StatusInternalServerError || e.Error != errUncertain || e.Gen == 0 {
		t.Fatalf("uncertain: %d %+v", code, e)
	}
	if has(t, p, kitchen1, "inbox") || !has(t, p, kitchen2, "inbox") {
		t.Fatal("fake: the first line should have landed, alone")
	}
	if len(f.s.undo.entries) != 0 || len(f.sync.noted("personal")) != 0 || f.sync.count("personal") != 1 {
		t.Fatalf("uncertain recorded: entries %d, noted %q, pushes %d", len(f.s.undo.entries), f.sync.noted("personal"), f.sync.count("personal"))
	}
	if evs := viewEvents(t, c); len(evs) != 1 || evs[0].Gen != e.Gen || evs[0].Threads != nil {
		t.Fatalf("view %+v", evs)
	}
	if code, e := failedTag(t, f.s, form("action", "undo")); code != http.StatusConflict || e.Undo != undoGone || has(t, p, kitchen1, "inbox") {
		t.Fatalf("z after an uncertain write: %d %+v", code, e)
	}

	// Nothing landed, but the read-back fails: uncertain too.
	p.Notmuch(t, "tag", "+inbox", "--", testmail.QuoteID(kitchen1))
	set("prefix", "0")
	set("blind", "")
	code, e = failedTag(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	if code != http.StatusInternalServerError || e.Error != errUncertain || len(f.s.undo.entries) != 0 {
		t.Fatalf("blind: %d %+v", code, e)
	}
}

// An undo that fails having committed nothing keeps its entry (later); one
// that committed part, or can't be read back, drops it (dropped), and z
// again finds nothing: a message restored by the failed run and archived
// again since is not restored twice.
func TestUndoFailed(t *testing.T) {
	f, set, c := tagFixtureFake(t)
	p := f.env.Account(t, "personal")
	ids := esc(kitchen1, kitchen2)

	whole := tagOK(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	set("prefix", "0")
	code, e := failedTag(t, f.s, form("action", "undo", "id", whole.ID))
	if code != http.StatusInternalServerError || e.Undo != undoLater || len(f.s.undo.entries) != 1 {
		t.Fatalf("clean undo failure: %d %+v", code, e)
	}
	set("prefix", "1")
	code, e = failedTag(t, f.s, form("action", "undo", "id", whole.ID))
	if code != http.StatusInternalServerError || e.Error != errUncertain || e.Undo != undoDropped || len(f.s.undo.entries) != 0 {
		t.Fatalf("uncertain undo: %d %+v", code, e)
	}
	if !has(t, p, kitchen1, "inbox") || has(t, p, kitchen2, "inbox") {
		t.Fatal("fake: the first line alone should be back")
	}
	if evs := viewEvents(t, c); len(evs) == 0 || evs[len(evs)-1].Threads != nil {
		t.Fatalf("uncertain undo's view %+v", evs)
	}
	p.Notmuch(t, "tag", "-inbox", "--", testmail.QuoteID(kitchen1)) // archived again, elsewhere
	if code, e := failedTag(t, f.s, form("action", "undo", "id", whole.ID)); code != http.StatusConflict || e.Undo != undoGone {
		t.Fatalf("z after a dropped undo: %d %+v", code, e)
	}
	if has(t, p, kitchen1, "inbox") || has(t, p, kitchen2, "inbox") {
		t.Fatal("a dropped undo restored mail")
	}
}

// D4: neither a failed write nor an undo retried later can resurrect or
// re-restore mail another writer moved meanwhile.
func TestTagNoResurrection(t *testing.T) {
	f, set, _ := tagFixtureFake(t)
	p := f.env.Account(t, "personal")
	ids := esc(kitchen1, kitchen2)

	// 1. Our archive commits nothing and fails; meanwhile another writer
	// archives kitchen2. The read-back can't tell its change from ours:
	// uncertain, no entry, so no undo can put kitchen2 back.
	set("prefix", "0")
	set("after", "-inbox -- "+testmail.QuoteID(kitchen2))
	if code, e := failedTag(t, f.s, form("account", "personal", "ids", ids, "action", "archive")); code != http.StatusInternalServerError || e.Error != errUncertain {
		t.Fatalf("another writer's change: %d %+v", code, e)
	}
	failedTag(t, f.s, form("action", "undo"))
	if has(t, p, kitchen2, "inbox") || !has(t, p, kitchen1, "inbox") {
		t.Fatalf("after z: %v %v", tagsOf(t, p, kitchen1), tagsOf(t, p, kitchen2))
	}

	// 2. An archive, its undo failing clean (entry kept); between the
	// attempts another writer trashes kitchen2. The retry restores
	// kitchen1 and leaves kitchen2 in Trash, out of the inbox.
	p.Notmuch(t, "tag", "+inbox", "--", testmail.QuoteID(kitchen2))
	whole := tagOK(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	set("prefix", "0")
	if code, e := failedTag(t, f.s, form("action", "undo", "id", whole.ID)); e.Undo != undoLater {
		t.Fatalf("clean undo failure: %d %+v", code, e)
	}
	p.Notmuch(t, "tag", "+trash", "--", testmail.QuoteID(kitchen2))
	u := tagOK(t, f.s, form("action", "undo", "id", whole.ID))
	if !slices.Equal(u.IDs, strings.Fields(esc(kitchen1))) || !has(t, p, kitchen1, "inbox") || has(t, p, kitchen2, "inbox") {
		t.Fatalf("retried undo %+v: %v %v", u, tagsOf(t, p, kitchen1), tagsOf(t, p, kitchen2))
	}

	// 3. The same race inside the undo's own run: kitchen2 is trashed
	// after the undo's read and before its write. The line's own query,
	// judged under the write lock, skips it.
	p.Notmuch(t, "tag", "-trash", "+inbox", "--", testmail.QuoteID(kitchen2))
	whole = tagOK(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	set("before", "+trash -- "+testmail.QuoteID(kitchen2))
	u = tagOK(t, f.s, form("action", "undo", "id", whole.ID))
	if !slices.Equal(u.IDs, strings.Fields(esc(kitchen1))) || !has(t, p, kitchen1, "inbox") || has(t, p, kitchen2, "inbox") || !has(t, p, kitchen2, "trash") {
		t.Fatalf("undo racing a trash %+v: %v %v", u, tagsOf(t, p, kitchen1), tagsOf(t, p, kitchen2))
	}

	// 4. Everything it touched changed since: nothing restored, the entry
	// spent, and the answer says so.
	p.Notmuch(t, "tag", "-trash", "+inbox", "--", testmail.QuoteID(kitchen2))
	whole = tagOK(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	p.Notmuch(t, "tag", "+trash", "--", testmail.QuoteID(kitchen1), "or", testmail.QuoteID(kitchen2))
	code, e := failedTag(t, f.s, form("action", "undo", "id", whole.ID))
	if code != http.StatusConflict || !e.Spent || e.Error != nothingLeft || e.Undo != undoGone || len(f.s.undo.entries) != 0 {
		t.Fatalf("spent undo: %d %+v", code, e)
	}
	if has(t, p, kitchen1, "inbox") || has(t, p, kitchen2, "inbox") {
		t.Fatal("a spent undo restored mail")
	}

	// 5. Another writer put kitchen1 back already: the undo restores
	// kitchen2 alone, and names and notes only what it restored.
	p.Notmuch(t, "tag", "-trash", "+inbox", "--", testmail.QuoteID(kitchen1), "or", testmail.QuoteID(kitchen2))
	whole = tagOK(t, f.s, form("account", "personal", "ids", ids, "action", "archive"))
	p.Notmuch(t, "tag", "+inbox", "--", testmail.QuoteID(kitchen1))
	notes := len(f.sync.noted("personal"))
	u = tagOK(t, f.s, form("action", "undo", "id", whole.ID))
	if !slices.Equal(u.IDs, strings.Fields(esc(kitchen2))) || !slices.Equal(f.sync.noted("personal")[notes:], []string{kitchen2}) {
		t.Fatalf("undo after another's restore %+v, noted %q", u, f.sync.noted("personal")[notes:])
	}
}

// E1: an undo whose write succeeded is noted at once, even when a pull
// puts Gmail's state back before the read that decides the answer: the
// answer says nothing was left, but the replay still carries the undo.
func TestUndoNotedBeforeReadBack(t *testing.T) {
	f, set, c := tagFixtureFake(t)
	p := f.env.Account(t, "personal")
	whole := tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1, kitchen2), "action", "archive"))
	viewEvents(t, c)
	notes := len(f.sync.noted("personal"))
	set("revert", "-inbox -- "+testmail.QuoteID(kitchen1)+" or "+testmail.QuoteID(kitchen2))
	code, e := failedTag(t, f.s, form("action", "undo", "id", whole.ID))
	if code != http.StatusConflict || !e.Spent {
		t.Fatalf("undo reverted under it: %d %+v", code, e)
	}
	if has(t, p, kitchen1, "inbox") || has(t, p, kitchen2, "inbox") {
		t.Fatal("fake: the revert should have landed")
	}
	f.sync.mu.Lock()
	calls := slices.Clone(f.sync.noteChanges["personal"])
	f.sync.mu.Unlock()
	if got := f.sync.noted("personal")[notes:]; !slices.Equal(got, []string{kitchen1, kitchen2}) || fmt.Sprint(calls[len(calls)-1]) != "[+inbox]" {
		t.Fatalf("undo noted %q %q", got, calls)
	}
	if evs := viewEvents(t, c); len(evs) != 1 {
		t.Fatalf("views %+v", evs)
	}

	// The write lands and the read after it fails: still noted, and the
	// answer names what it wrote.
	p.Notmuch(t, "tag", "+inbox", "--", testmail.QuoteID(kitchen1), "or", testmail.QuoteID(kitchen2))
	whole = tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1, kitchen2), "action", "archive"))
	viewEvents(t, c)
	notes = len(f.sync.noted("personal"))
	set("revert", "+unrelated -- id:nobody@example.org")
	set("blind", "")
	u := tagOK(t, f.s, form("action", "undo", "id", whole.ID))
	os.Remove(filepath.Join(filepath.Dir(notmuch.Binary), "blinded"))
	os.Remove(filepath.Join(filepath.Dir(notmuch.Binary), "blind"))
	if !slices.Equal(u.IDs, strings.Fields(esc(kitchen1, kitchen2))) || !slices.Equal(f.sync.noted("personal")[notes:], []string{kitchen1, kitchen2}) {
		t.Fatalf("undo read blind %+v, noted %q", u, f.sync.noted("personal")[notes:])
	}
	if evs := viewEvents(t, c); len(evs) != 1 {
		t.Fatalf("blind undo's view %+v", evs)
	}
	if !has(t, p, kitchen1, "inbox") || !has(t, p, kitchen2, "inbox") {
		t.Fatal("the undo didn't land")
	}
}

// E2: unstar writes and notes only what the read found flagged, so its
// replay can't clear a star a pull brings in on another message.
func TestUnstarNotesFlaggedOnly(t *testing.T) {
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	if has(t, p, kitchen1, "flagged") || !has(t, p, kitchen2, "flagged") {
		t.Fatal("fixture: kitchen2 flagged, kitchen1 not")
	}
	resp := tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1, kitchen2), "action", "unstar"))
	if !slices.Equal(resp.IDs, strings.Fields(esc(kitchen2))) || fmt.Sprint(resp.Groups) != fmt.Sprint([]tagGroupView{{[]string{"-flagged"}, strings.Fields(esc(kitchen2))}}) {
		t.Fatalf("unstar wrote %+v", resp)
	}
	if got := f.sync.noted("personal"); !slices.Equal(got, []string{kitchen2}) {
		t.Fatalf("NoteWrite %q", got)
	}
}

// E3: the desk's body cap holds maxDeskIDs of the longest ids parseIDs
// takes, every byte in its worst encoding; a byte more is refused.
func TestDeskBodyCap(t *testing.T) {
	f := newTagFixture(t)
	const alphabet = "+@!#$&" // each escaped by QueryEscape, so %25XX on the wire
	ids := make([]string, maxDeskIDs)
	for i := range ids {
		var b strings.Builder
		for n, k := i, 0; k < 5; n, k = n/len(alphabet), k+1 {
			b.WriteByte(alphabet[n%len(alphabet)])
		}
		ids[i] = b.String() + strings.Repeat("+", maxIDBytes-5)
	}
	body := form("account", "personal", "ids", esc(ids...), "action", "archive").Encode()
	if len(body) > maxDeskBody || len(body) < maxDeskIDs*(5*maxIDBytes+1)-1 {
		t.Fatalf("body %d bytes, cap %d: not the worst case", len(body), maxDeskBody)
	}
	do := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/tag", strings.NewReader(body))
		r.Host = host
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://"+host)
		withCookie(r)
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, r)
		return w
	}
	if w := do(body); w.Code != http.StatusOK {
		t.Fatalf("%d worst-case ids (%d bytes): %d %s", maxDeskIDs, len(body), w.Code, w.Body)
	}
	over := body + "&pad=" + strings.Repeat("x", maxDeskBody-len(body)-len("&pad=")+1)
	if w := do(over); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d bytes: %d %s", len(over), w.Code, w.Body)
	}
}

// On the phone a thread is refused before an undo is dispatched, and the
// entry the undo named is still there.
func TestPhoneUndoWithThread(t *testing.T) {
	f := newTagFixture(t)
	h := f.s.PhoneHandler(pairedPhone())
	k := find(t, rows(t, f.s, "/"), "Kitchen quote")
	desk := tagOK(t, f.s, form("action", "archive", "account", "personal", "ids", esc(k.ThreadIDs...)))
	if w := phonePost(h, "/tag", form("action", "undo", "id", desk.ID, "thread", k.Thread)); w.Code != http.StatusBadRequest {
		t.Fatalf("phone undo with a thread: %d %s", w.Code, w.Body)
	}
	if inInbox(t, f.s, "Kitchen quote") || len(f.s.undo.entries) != 1 {
		t.Fatal("the refused undo ran or lost its entry")
	}
	if w := phonePost(h, "/tag", form("action", "undo", "id", desk.ID)); w.Code != http.StatusOK || !inInbox(t, f.s, "Kitchen quote") {
		t.Fatalf("phone undo: %d %s", w.Code, w.Body)
	}
}

// A view names at most MaxViewThreads threads in at most MaxViewData
// bytes; past either it names none.
func TestViewThreads(t *testing.T) {
	refs := func(n int, account string) []ThreadRef {
		out := make([]ThreadRef, n)
		for i := range out {
			out[i] = ThreadRef{account, fmt.Sprintf("%016x", i)}
		}
		return out
	}
	if got := ViewThreads(refs(MaxViewThreads, "personal")); len(got) != MaxViewThreads {
		t.Fatalf("%d threads kept", len(got))
	}
	if ViewThreads(refs(MaxViewThreads+1, "personal")) != nil {
		t.Fatal("past the count")
	}
	long := strings.Repeat("a", 32)
	if ViewThreads(refs(MaxViewThreads, long)) != nil {
		t.Fatal("past the bytes")
	}
	if ViewThreads(nil) != nil {
		t.Fatal("nil")
	}
}

// An undo's view names the threads its messages are in when it runs:
// mail that arrived since may have merged the threads of the write.
func TestUndoViewAfterMerge(t *testing.T) {
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	renee := "renee-cafe-20260714@francois.example"
	threadOf := func(id string) string {
		var out []string
		if err := json.Unmarshal(p.Notmuch(t, "search", "--format=json", "--output=threads", "--exclude=false", "--", testmail.QuoteID(id)), &out); err != nil || len(out) != 1 {
			t.Fatalf("thread of %s: %q %v", id, out, err)
		}
		return strings.TrimPrefix(out[0], "thread:")
	}
	resp := tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1, renee), "action", "archive"))
	before := []string{threadOf(kitchen1), threadOf(renee)}
	if before[0] == before[1] {
		t.Fatal("fixture: two threads")
	}
	// A reply to both joins them.
	msg := fmt.Sprintf("From: late@reply.example\nTo: robin@hale.example\nSubject: Re: both\nDate: Tue, 2 Jun 2026 09:00:00 +0000\nMessage-ID: <join@reply.example>\nReferences: <%s> <%s>\n\nboth\n", kitchen1, renee)
	if err := os.WriteFile(filepath.Join(p.Root, "gmail", "mail", "cur", "join:2,"), []byte(msg), 0o644); err != nil {
		t.Fatal(err)
	}
	p.Notmuch(t, "new", "--quiet")
	merged := threadOf(kitchen1)
	if threadOf(renee) != merged {
		t.Fatal("the reply didn't join the threads")
	}
	c := f.s.Hub.Subscribe()
	defer f.s.Hub.unsubscribe(c)
	tagOK(t, f.s, form("action", "undo", "id", resp.ID))
	if evs := viewEvents(t, c); len(evs) != 1 || !slices.Equal(evs[0].Threads, []ThreadRef{{"personal", merged}}) {
		t.Fatalf("undo's view %+v; threads were %v, now %s", evs, before, merged)
	}
}
