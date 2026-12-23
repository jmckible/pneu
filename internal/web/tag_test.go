package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jmckible/pneu/internal/gmi"
	"github.com/jmckible/pneu/internal/notmuch"
	"github.com/jmckible/pneu/internal/testmail"
)

const (
	kitchen1 = "0100019a7c3e-kitchen-1@delgadobuild.example"
	kitchen2 = "0100019a9d11-kitchen-2@delgadobuild.example"
	ssoPR    = "northwind/app/pull/4821@codehost.example"
)

type fakeSyncer struct {
	mu     sync.Mutex
	pushes map[string]int
	notes  map[string][]string // account -> every id passed to NoteWrite
	// account -> the changes of each NoteWrite call
	noteChanges map[string][][]string
	syncs       int                   // SyncNow calls
	queued      map[string]bool       // accounts SyncNow was called for: Status says Queued
	sent        []sentMsg             // every Send, failed ones included
	sendErr     error                 // Send's answer
	sendOut     string                // Send's Result.Output
	sendCtx     context.Context       // the last Send's context
	onSend      func()                // runs as Send starts, before it records anything
	onSyncNow   func()                // runs as SyncNow returns
	states      map[string]gmi.Status // Status overrides per account
	reauths     []string              // accounts Reauth was called for
	reURL       string                // Reauth's answer
	reErr       error
	cancels     []string // CancelReauth calls
}

func (f *fakeSyncer) setStatus(account string, st gmi.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.states == nil {
		f.states = map[string]gmi.Status{}
	}
	f.states[account] = st
}

func (f *fakeSyncer) Reauth(ctx context.Context, account string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reauths = append(f.reauths, account)
	return f.reURL, f.reErr
}

func (f *fakeSyncer) CancelReauth(account string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, account)
	return nil
}

type sentMsg struct {
	account string
	raw     []byte
}

func (f *fakeSyncer) Send(ctx context.Context, account string, msg io.Reader) (gmi.Result, error) {
	raw, err := io.ReadAll(msg)
	if err != nil {
		return gmi.Result{}, err
	}
	if f.onSend != nil {
		f.onSend()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCtx = ctx
	f.sent = append(f.sent, sentMsg{account, raw})
	// As gmi.Exec reports it: -1 when gmi never started, lieer's exit status otherwise.
	code := 0
	switch {
	case errors.Is(f.sendErr, gmi.ErrBusy):
		code = -1
	case f.sendErr != nil:
		code = 1
	}
	// The whole of sendOut is the stream gmi.Exec scans.
	return gmi.Result{Account: account, Op: gmi.OpSend, ExitCode: code, Output: f.sendOut, Err: f.sendErr,
		Scanned: true, SendLine: strings.Contains(f.sendOut, "sending message")}, f.sendErr
}

func (f *fakeSyncer) NoteWrite(account string, changes, ids []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notes == nil {
		f.notes = map[string][]string{}
		f.noteChanges = map[string][][]string{}
	}
	f.notes[account] = append(f.notes[account], ids...)
	f.noteChanges[account] = append(f.noteChanges[account], changes)
}

func (f *fakeSyncer) noted(account string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.notes[account])
}

func (f *fakeSyncer) RequestPush(account string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pushes[account]++
	return nil
}

func (f *fakeSyncer) SyncNow(account string) error {
	f.mu.Lock()
	f.syncs++
	if f.queued == nil {
		f.queued = map[string]bool{}
	}
	f.queued[account] = true
	hook := f.onSyncNow
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

// PollDelay is a 30s period doubled per failure, as the engine's.
func (f *fakeSyncer) PollDelay(account string) (time.Duration, error) {
	st, _ := f.Status(account)
	return 30 * time.Second << min(st.Failures, 5), nil
}

func (f *fakeSyncer) Status(account string) (gmi.Status, error) {
	f.mu.Lock()
	st, ok := f.states[account]
	queued := f.queued[account]
	f.mu.Unlock()
	if !ok {
		st = gmi.Status{LastSync: time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC), Pulled: true, State: gmi.StateReady}
		st.LastPush = st.LastSync.Add(time.Minute)
		if account == "work" {
			st = gmi.Status{LastErr: errors.New("gmi exited 1"), Failures: 2, Running: true, Pulled: true, State: gmi.StateReady}
		}
	}
	st.Queued = st.Queued || queued
	return st, nil
}

func (f *fakeSyncer) count(account string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pushes[account]
}

type tagFixture struct {
	env  testmail.Env
	s    *Server
	sync *fakeSyncer
	fake string // fakeNotmuch's directory (tagFixtureFake)
}

func newTagFixture(t *testing.T) tagFixture {
	t.Helper()
	return tagFixtureOn(t, "")
}

// tagFixtureOn is newTagFixture with bin in place of notmuch.
func tagFixtureOn(t *testing.T, bin string) tagFixture {
	t.Helper()
	env := testmail.Setup(t)
	s := serverOn(t, env.Accounts, host, bin)
	f := &fakeSyncer{pushes: map[string]int{}}
	s.Syncer = f
	return tagFixture{env: env, s: s, sync: f}
}

// post sends form exactly as the browser will: urlencoded, same-origin, cookie.
func post(s http.Handler, form url.Values, mods ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/tag", strings.NewReader(form.Encode()))
	r.Host = host
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://"+host)
	withCookie(r)
	for _, m := range mods {
		m(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

// esc renders ids the way data-msgids carries them.
func esc(ids ...string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = url.QueryEscape(id)
	}
	return strings.Join(out, " ")
}

func form(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func tagOK(t *testing.T, s http.Handler, f url.Values) tagResponse {
	t.Helper()
	w := post(s, f)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /tag %v: %d %s", f, w.Code, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type %q", ct)
	}
	var resp tagResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.OK {
		t.Fatalf("not ok: %s", w.Body)
	}
	return resp
}

func tagsOf(t *testing.T, a testmail.Account, id string) []string {
	t.Helper()
	var tags []string
	out := a.Notmuch(t, "search", "--format=json", "--output=tags", "--exclude=false", "--", testmail.QuoteID(id))
	if err := json.Unmarshal(out, &tags); err != nil {
		t.Fatal(err)
	}
	return tags
}

func has(t *testing.T, a testmail.Account, id, tag string) bool {
	t.Helper()
	return slices.Contains(tagsOf(t, a, id), tag)
}

func inInbox(t *testing.T, s http.Handler, subject string) bool {
	t.Helper()
	for _, r := range rows(t, s, "/") {
		if strings.HasPrefix(r.Subject, subject) {
			return true
		}
	}
	return false
}

func TestTagArchiveUndo(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	k := find(t, rows(t, f.s, "/"), "Kitchen quote")

	resp := tagOK(t, f.s, form("account", "personal", "ids", esc(k.MsgIDs...), "action", "archive"))
	if resp.Action != "archive" || resp.Account != "personal" || resp.ID == "" ||
		!slices.Equal(resp.IDs, strings.Fields(esc(kitchen1, kitchen2))) || !slices.Equal(resp.Changes, []string{"-inbox"}) {
		t.Fatalf("response %+v", resp)
	}
	if has(t, p, kitchen1, "inbox") || has(t, p, kitchen2, "inbox") {
		t.Fatal("archive left inbox")
	}
	if !has(t, p, kitchen2, "unread") || !has(t, p, kitchen2, "flagged") {
		t.Fatal("archive touched other tags")
	}
	if inInbox(t, f.s, "Kitchen quote") {
		t.Fatal("archived thread still listed")
	}
	if n := f.sync.count("personal"); n != 1 {
		t.Fatalf("pushes %d", n)
	}
	if got := f.sync.noted("personal"); !slices.Equal(got, []string{kitchen1, kitchen2}) {
		t.Fatalf("NoteWrite got %q", got)
	}
	f.sync.mu.Lock()
	changes := f.sync.noteChanges["personal"]
	f.sync.mu.Unlock()
	if len(changes) != 1 || !slices.Equal(changes[0], []string{"-inbox"}) {
		t.Fatalf("NoteWrite changes %q, want the archive's", changes)
	}

	undo := tagOK(t, f.s, form("action", "undo"))
	if undo.Action != "undo" || undo.Undid != "archive" || undo.ID != resp.ID || !slices.Equal(undo.Changes, []string{"+inbox"}) ||
		!slices.Equal(undo.IDs, resp.IDs) || undo.Account != "personal" {
		t.Fatalf("undo %+v", undo)
	}
	if !inInbox(t, f.s, "Kitchen quote") {
		t.Fatal("undo did not restore the thread")
	}
	if n := f.sync.count("personal"); n != 2 {
		t.Fatalf("pushes %d", n)
	}
	// Undo pops: nothing left.
	if w := post(f.s, form("action", "undo")); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"ok":false`) {
		t.Fatalf("second undo: %d %s", w.Code, w.Body)
	}
	if f.sync.count("personal") != 2 || f.sync.count("work") != 0 {
		t.Fatalf("pushes %v", f.sync.pushes)
	}
}

func TestTagTrashUndo(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	v := f.env.Account(t, "work")
	sso := find(t, rows(t, f.s, "/"), "[northwind/app] SSO")
	if !slices.Contains(sso.MsgIDs, ssoPR) {
		t.Fatalf("sso ids %q", sso.MsgIDs)
	}
	resp := tagOK(t, f.s, form("account", "work", "ids", esc(sso.MsgIDs...), "action", "trash"))
	if !slices.Equal(resp.Changes, []string{"+trash", "-inbox", "-spam"}) {
		t.Fatalf("changes %v", resp.Changes)
	}
	for _, id := range sso.MsgIDs {
		if tags := tagsOf(t, v, id); !slices.Contains(tags, "trash") || slices.Contains(tags, "inbox") {
			t.Fatalf("%s tags %v", id, tags)
		}
	}
	if inInbox(t, f.s, "[northwind/app] SSO") {
		t.Fatal("trashed thread still listed")
	}
	// Another action in between: undo by id still reaches the trash.
	tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1), "action", "archive"))
	tagOK(t, f.s, form("action", "undo", "id", resp.ID))
	for _, id := range sso.MsgIDs {
		if tags := tagsOf(t, v, id); slices.Contains(tags, "trash") || !slices.Contains(tags, "inbox") {
			t.Fatalf("%s after undo: %v", id, tags)
		}
	}
	if !inInbox(t, f.s, "[northwind/app] SSO") {
		t.Fatal("undo did not restore the thread")
	}
	if f.sync.count("work") != 2 || f.sync.count("personal") != 1 {
		t.Fatalf("pushes %v", f.sync.pushes)
	}
	if w := post(f.s, form("action", "undo", "id", resp.ID)); w.Code != http.StatusConflict {
		t.Fatalf("undo of popped id: %d", w.Code)
	}
}

func TestTagSpamUndo(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	v := f.env.Account(t, "work")
	sso := find(t, rows(t, f.s, "/"), "[northwind/app] SSO")
	resp := tagOK(t, f.s, form("account", "work", "ids", esc(sso.MsgIDs...), "action", "spam"))
	if !slices.Equal(resp.Changes, []string{"+spam", "-inbox", "-trash"}) || resp.ID == "" {
		t.Fatalf("changes %v, undo id %q", resp.Changes, resp.ID)
	}
	for _, id := range sso.MsgIDs {
		if tags := tagsOf(t, v, id); !slices.Contains(tags, "spam") || slices.Contains(tags, "inbox") || slices.Contains(tags, "trash") {
			t.Fatalf("%s tags %v", id, tags)
		}
	}
	if inInbox(t, f.s, "[northwind/app] SSO") {
		t.Fatal("spammed thread still listed")
	}
	find(t, rows(t, f.s, "/spam"), "[northwind/app] SSO")
	tagOK(t, f.s, form("action", "undo", "id", resp.ID))
	for _, id := range sso.MsgIDs {
		if tags := tagsOf(t, v, id); slices.Contains(tags, "spam") || !slices.Contains(tags, "inbox") {
			t.Fatalf("%s after undo: %v", id, tags)
		}
	}
	if !inInbox(t, f.s, "[northwind/app] SSO") {
		t.Fatal("undo did not restore the thread")
	}
	if f.sync.count("work") != 2 {
		t.Fatalf("pushes %v", f.sync.pushes)
	}
}

func TestTagStar(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	cabin := find(t, rows(t, f.s, "/"), "Cabin weekend")
	var all []string
	if err := json.Unmarshal(p.Notmuch(t, "search", "--format=json", "--output=messages", "--sort=newest-first", "--", "thread:"+cabin.Thread), &all); err != nil {
		t.Fatal(err)
	}
	if len(all) < 3 {
		t.Fatalf("cabin thread %q", all)
	}
	newest := all[0]
	// Oldest first in the request: the server picks by date, not position.
	req := slices.Clone(all)
	slices.Reverse(req)
	resp := tagOK(t, f.s, form("account", "personal", "ids", esc(req...), "action", "star"))
	if !slices.Equal(resp.IDs, []string{url.QueryEscape(newest)}) {
		t.Fatalf("starred %v want %s", resp.IDs, newest)
	}
	for _, id := range all {
		if has(t, p, id, "flagged") != (id == newest) {
			t.Fatalf("%s flagged=%v", id, !(id == newest))
		}
	}
	tagOK(t, f.s, form("action", "undo"))
	for _, id := range all {
		if has(t, p, id, "flagged") {
			t.Fatalf("%s still flagged after undo", id)
		}
	}
	if f.sync.count("personal") != 2 {
		t.Fatalf("pushes %v", f.sync.pushes)
	}
}

func TestTagUnstar(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	p.Notmuch(t, "tag", "+flagged", "--", testmail.QuoteID(kitchen1))
	k := find(t, rows(t, f.s, "/"), "Kitchen quote")
	if !slices.Equal(k.ThreadIDs, []string{kitchen1, kitchen2}) {
		t.Fatalf("thread ids %q", k.ThreadIDs)
	}
	// A flagged reply that came after the page was drawn.
	late := addReply(t, p, kitchen2, "kitchen-late@delgadobuild.example", "+flagged")

	// The row's unstar names the thread as it rendered (data-thread-ids):
	// both of its flagged messages go, the late reply stays starred. A
	// thread beside the ids (a page from before) selects nothing.
	resp := tagOK(t, f.s, form("account", "personal", "ids", esc(k.ThreadIDs...), "action", "unstar", "thread", k.Thread))
	if got := slices.Sorted(slices.Values(resp.IDs)); !slices.Equal(got, strings.Fields(esc(kitchen1, kitchen2))) {
		t.Fatalf("unstarred %v", resp.IDs)
	}
	if has(t, p, kitchen1, "flagged") || has(t, p, kitchen2, "flagged") {
		t.Fatal("flag left behind")
	}
	if !has(t, p, late, "flagged") {
		t.Fatal("unstar took a reply the page never rendered")
	}
	// Nothing flagged among them: ok, no write, no push, nothing to undo.
	none := tagOK(t, f.s, form("account", "personal", "ids", esc(k.ThreadIDs...), "action", "unstar"))
	if none.ID != "" || len(none.IDs) != 0 {
		t.Fatalf("no-op unstar %+v", none)
	}
	if f.sync.count("personal") != 1 {
		t.Fatalf("pushes %v", f.sync.pushes)
	}
	// Undo puts back exactly what the unstar took.
	undo := tagOK(t, f.s, form("action", "undo"))
	if undo.Undid != "unstar" || !has(t, p, kitchen1, "flagged") || !has(t, p, kitchen2, "flagged") || !has(t, p, late, "flagged") {
		t.Fatalf("undo %+v", undo)
	}
	// Fewer ids, fewer messages: the flagged among the given ids only.
	resp = tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen2), "action", "unstar"))
	if !slices.Equal(resp.IDs, []string{url.QueryEscape(kitchen2)}) || !has(t, p, kitchen1, "flagged") || has(t, p, kitchen2, "flagged") {
		t.Fatalf("id-scoped unstar %+v", resp)
	}
}

// addReply files a new message replying to parent in a's maildir with
// the given tag changes, as a sync bringing it in after a page was drawn
// would, and returns its id.
func addReply(t *testing.T, a testmail.Account, parent, id string, tags ...string) string {
	t.Helper()
	msg := fmt.Sprintf("From: late@reply.example\nTo: robin@hale.example\nSubject: Re: late\nDate: Tue, 2 Jun 2026 09:00:00 +0000\nMessage-ID: <%s>\nIn-Reply-To: <%s>\nReferences: <%s>\n\nlate reply\n", id, parent, parent)
	if err := os.WriteFile(filepath.Join(a.Root, "gmail", "mail", "cur", "late-"+strings.ReplaceAll(id, "@", "_")+":2,"), []byte(msg), 0o644); err != nil {
		t.Fatal(err)
	}
	a.Notmuch(t, "new", "--quiet")
	a.Notmuch(t, append(append([]string{"tag", "+inbox"}, tags...), "--", testmail.QuoteID(id))...)
	var threads []string
	if err := json.Unmarshal(a.Notmuch(t, "search", "--format=json", "--output=threads", "--", testmail.QuoteID(id)+" or "+testmail.QuoteID(parent)), &threads); err != nil || len(threads) != 1 {
		t.Fatalf("the reply isn't in its parent's thread: %q %v", threads, err)
	}
	return id
}

var unreadAttrRE = regexp.MustCompile(`<main class="thread" data-account="([^"]*)" data-thread="([^"]*)" data-msgids="([^"]*)" data-unread-ids="([^"]*)"[^>]*>`)

func TestTagReadOnOpen(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	k := find(t, rows(t, f.s, "/"), "Kitchen quote")

	page := getOK(t, f.s, k.URL)
	m := unreadAttrRE.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no thread main in page")
	}
	if got := html.UnescapeString(m[3]); got != esc(kitchen1, kitchen2) {
		t.Fatalf("data-msgids %q", got)
	}
	unread := html.UnescapeString(m[4])
	if unread != esc(kitchen2) {
		t.Fatalf("data-unread-ids %q", unread)
	}
	// GET did not tag.
	if !has(t, p, kitchen2, "unread") || f.sync.count("personal") != 0 {
		t.Fatal("GET changed tags")
	}

	read := tagOK(t, f.s, form("account", "personal", "ids", unread, "action", "read"))
	if has(t, p, kitchen2, "unread") {
		t.Fatal("read left unread")
	}
	if read.ID != "" {
		t.Fatalf("read-on-open got an undo id: %+v", read)
	}
	if m := unreadAttrRE.FindStringSubmatch(getOK(t, f.s, k.URL)); m == nil || m[4] != "" {
		t.Fatalf("after read: %q", m)
	}
	if r := find(t, rows(t, f.s, "/"), "Kitchen quote"); strings.Contains(r.Class, "unread") {
		t.Fatalf("row class %q", r.Class)
	}

	tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen1, kitchen2), "action", "unread"))
	if !has(t, p, kitchen1, "unread") || !has(t, p, kitchen2, "unread") {
		t.Fatal("unread not applied")
	}
	u := tagOK(t, f.s, form("action", "undo"))
	if u.Undid != "unread" || has(t, p, kitchen1, "unread") || has(t, p, kitchen2, "unread") {
		t.Fatalf("undo unread %+v", u)
	}
	// read-on-open never went on the ring: nothing further to undo, and it
	// didn't push an older action out of the ring either.
	if w := post(f.s, form("action", "undo")); w.Code != http.StatusConflict {
		t.Fatalf("undo past read: %d %s", w.Code, w.Body)
	}
	if has(t, p, kitchen2, "unread") {
		t.Fatal("undo reverted read-on-open")
	}
	if f.sync.count("personal") != 3 {
		t.Fatalf("pushes %v", f.sync.pushes)
	}
	for range undoDepth + 5 {
		tagOK(t, f.s, form("account", "personal", "ids", esc(kitchen2), "action", "read"))
	}
	if len(f.s.undo.entries) != 0 {
		t.Fatalf("reads filled the ring: %d", len(f.s.undo.entries))
	}
}

// holdLock keeps a `notmuch tag --batch` open (it holds the Xapian write lock
// while its stdin is open), as notmuch's TestTagLocked does, until the
// func it returns is called or the test ends.
func holdLock(t *testing.T, a testmail.Account) func() {
	t.Helper()
	cmd := exec.Command("notmuch", "tag", "--batch")
	cmd.Env = a.Environ()
	w, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		w.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("holder: %v", err)
		}
	})
	t.Cleanup(release)
	fmt.Fprintln(w, "+holder -- "+testmail.QuoteID(kitchen1))
	// Asked of the lock file itself: a write that is merely slow says
	// nothing of who holds the lock.
	f, err := os.Open(filepath.Join(a.Root, ".notmuch", "xapian", "flintlock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	wait(t, "the holder to take the lock", func() bool {
		const ofdGetlk = 36 // F_OFD_GETLK, which syscall doesn't name
		lk := syscall.Flock_t{Type: syscall.F_WRLCK}
		if err := syscall.FcntlFlock(f.Fd(), ofdGetlk, &lk); err != nil {
			t.Fatal(err)
		}
		return lk.Type != syscall.F_UNLCK
	})
	return release
}

// A write that outlasts TagTimeout answers locked, having written nothing;
// one that ends inside it succeeds, however long notmuch was over it. New
// leaves the bound to notmuch.TagTimeout, whose value and effect
// notmuch's TestTagDefaultDeadline holds.
func TestTagDeadline(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	if f.s.TagTimeout != 0 {
		t.Errorf("New set a TagTimeout of %v", f.s.TagTimeout)
	}
	archive := form("account", "personal", "ids", esc(kitchen1), "action", "archive")

	holdNotmuch(t, f.s, `[ "$1" = tag ]`)
	f.s.TagTimeout = 300 * time.Millisecond
	start := time.Now()
	w := post(f.s, archive)
	took := time.Since(start)
	if w.Code != http.StatusServiceUnavailable || strings.TrimSpace(w.Body.String()) != `{"ok":false,"error":"locked"}` {
		t.Fatalf("a write past its deadline: %d %s", w.Code, w.Body)
	}
	// Ended by this deadline: no sooner, and not by notmuch's own.
	if took < f.s.TagTimeout || took >= notmuch.TagTimeout {
		t.Errorf("a deadline of %v answered after %v", f.s.TagTimeout, took)
	}
	if !has(t, p, kitchen1, "inbox") || len(f.s.undo.entries) != 0 || f.sync.count("personal") != 0 {
		t.Error("a write past its deadline wrote, or left an undo or a push")
	}

	held, open, _ := holdNotmuch(t, f.s, `[ "$1" = tag ]`)
	f.s.TagTimeout = time.Minute
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- post(f.s, archive) }()
	waitFile(t, held)
	select {
	case w := <-answered:
		t.Fatalf("answered %d with its write still running", w.Code)
	default:
	}
	open()
	if w := <-answered; w.Code != http.StatusOK || has(t, p, kitchen1, "inbox") || len(f.s.undo.entries) != 1 {
		t.Errorf("a write inside its deadline: %d %s, tags %v", w.Code, w.Body, tagsOf(t, p, kitchen1))
	}
}

func TestTagLocked(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	// Only the writes the lock stops have the short bound.
	locked := func(v url.Values) *httptest.ResponseRecorder {
		f.s.TagTimeout = 300 * time.Millisecond
		defer func() { f.s.TagTimeout = 0 }()
		return post(f.s, v)
	}
	p := f.env.Account(t, "personal")
	archived := tagOK(t, f.s, form("account", "work", "ids", esc(ssoPR), "action", "archive"))

	release := holdLock(t, p)
	w := locked(form("account", "personal", "ids", esc(kitchen1, kitchen2), "action", "archive"))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "2" ||
		strings.TrimSpace(w.Body.String()) != `{"ok":false,"error":"locked"}` {
		release()
		t.Fatalf("locked: %d %v %s", w.Code, w.Header(), w.Body)
	}
	release()
	if !has(t, p, kitchen1, "inbox") {
		t.Fatal("locked write applied")
	}
	if f.sync.count("personal") != 0 {
		t.Fatalf("push after failed write: %v", f.sync.pushes)
	}
	// The failed action left no undo entry: undo still reaches the work archive.
	if u := tagOK(t, f.s, form("action", "undo")); u.ID != archived.ID {
		t.Fatalf("undo hit %+v", u)
	}

	// A locked undo keeps its entry for a retry.
	v := f.env.Account(t, "work")
	archived = tagOK(t, f.s, form("account", "work", "ids", esc(ssoPR), "action", "archive"))
	release = holdLock(t, v)
	w = locked(form("action", "undo"))
	release()
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("locked undo: %d %s", w.Code, w.Body)
	}
	if u := tagOK(t, f.s, form("action", "undo")); u.ID != archived.ID || !has(t, v, ssoPR, "inbox") {
		t.Fatalf("retried undo %+v", u)
	}
}

func TestTagAuth(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	ok := form("account", "personal", "ids", esc(kitchen1), "action", "archive")
	for name, mod := range map[string]func(*http.Request){
		"no origin":    func(r *http.Request) { r.Header.Del("Origin") },
		"cross origin": func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
		"no cookie":    func(r *http.Request) { r.Header.Del("Cookie") },
	} {
		if w := post(f.s, ok, mod); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if !has(t, p, kitchen1, "inbox") || f.sync.count("personal") != 0 {
		t.Fatal("refused request wrote")
	}
}

func TestTagBadRequests(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	many := make([]string, maxDeskIDs+1)
	for i := range many {
		many[i] = fmt.Sprintf("m%d@example.com", i)
	}
	cases := map[string]url.Values{
		"unknown account": form("account", "nobody", "ids", esc(kitchen1), "action", "archive"),
		"no account":      form("ids", esc(kitchen1), "action", "archive"),
		"unknown action":  form("account", "personal", "ids", esc(kitchen1), "action", "delete"),
		"no action":       form("account", "personal", "ids", esc(kitchen1)),
		"no ids":          form("account", "personal", "ids", "  ", "action", "archive"),
		"newline id":      form("account", "personal", "ids", esc("a\nb@x"), "action", "archive"),
		"nul id":          form("account", "personal", "ids", "a%00b@x", "action", "archive"),
		"space id":        form("account", "personal", "ids", "a%20b@x", "action", "archive"),
		"bad escape":      form("account", "personal", "ids", "a%zzb@x", "action", "archive"),
		"long id":         form("account", "personal", "ids", esc(strings.Repeat("x", maxIDBytes-1)+"@y"), "action", "archive"),
		"too many ids":    form("account", "personal", "ids", esc(many...), "action", "archive"),
		"thread alone":    form("account", "personal", "thread", "0000000000000abc", "action", "archive"),
		"empty thread":    form("account", "personal", "ids", " ", "thread", "", "action", "archive"),
		"star missing":    form("account", "personal", "ids", esc("nope@example.com"), "action", "star"),
		"star elsewhere":  form("account", "work", "ids", esc(kitchen1), "action", "star"),
	}
	for name, v := range cases {
		w := post(f.s, v)
		if w.Code != http.StatusBadRequest || !strings.HasPrefix(w.Body.String(), `{"ok":false,"error":`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if len(f.sync.pushes) != 0 {
		t.Fatalf("pushes %v", f.sync.pushes)
	}
	// A bare '+' is a literal plus (PathUnescape), never a space.
	if ids, err := parseIDs("a+b@x a%2Bb%40x", maxDeskIDs); err != nil || !slices.Equal(ids, []string{"a+b@x"}) {
		t.Fatalf("plus id %q %v", ids, err)
	}
	// The limits themselves are allowed.
	tagOK(t, f.s, form("account", "personal", "ids", esc(many[:maxDeskIDs]...), "action", "archive"))
	tagOK(t, f.s, form("account", "personal", "ids", esc(strings.Repeat("x", maxIDBytes-2)+"@y"), "action", "archive"))
}

func TestChunkIDs(t *testing.T) {
	t.Parallel()
	ids := make([]string, 300)
	for i := range ids {
		ids[i] = strings.Repeat("x", 990) + fmt.Sprint(i)
	}
	chunks := chunkIDs(ids)
	if len(chunks) < 2 || !slices.Equal(slices.Concat(chunks...), ids) {
		t.Fatalf("%d chunks", len(chunks))
	}
	for _, c := range chunks {
		if q := notmuch.IDsQuery(c); len(q) > maxQuery {
			t.Fatalf("chunk query %d bytes", len(q))
		}
	}
}

func TestStatus(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	w := do(f.s, "GET", "/status", withCookie)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	want := `{"personal":{"lastSync":"2026-09-23T10:00:00Z","lastPush":"2026-09-23T10:01:00Z","failures":0,"running":false,"lastErr":null,"state":"ready","progress":null},` +
		`"work":{"lastSync":null,"lastPush":null,"failures":2,"running":true,"lastErr":"gmi exited 1","state":"ready","progress":null}}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Fatalf("status\n got %s\nwant %s", got, want)
	}
	if w := do(f.s, "GET", "/status", nil); w.Code != http.StatusForbidden {
		t.Fatalf("no cookie: %d", w.Code)
	}
	f.s.Syncer = nil
	if w := do(f.s, "GET", "/status", withCookie); strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatalf("nil syncer: %s", w.Body)
	}
}

// bigThread adds a synthetic n-message thread to a's maildir, all in the
// inbox, and returns its thread id.
func bigThread(t *testing.T, a testmail.Account, n int) (string, []string) {
	t.Helper()
	dir := filepath.Join(a.Root, "gmail", "mail", "cur")
	start := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	var ids []string
	for i := range n {
		id := fmt.Sprintf("big-%03d@thread.example", i)
		ids = append(ids, id)
		hdr := ""
		if i > 0 {
			hdr = "In-Reply-To: <big-000@thread.example>\nReferences: <big-000@thread.example>\n"
		}
		date := start.Add(time.Duration(i) * time.Second).Format(time.RFC1123Z)
		msg := fmt.Sprintf("From: a@thread.example\nTo: robin@hale.example\nSubject: big\nDate: %s\nMessage-ID: <%s>\n%s\nbody %d\n", date, id, hdr, i)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("big%04d:2,S", i)), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a.Notmuch(t, "new", "--quiet")
	a.Notmuch(t, "tag", "+inbox", "--", "subject:big")
	var threads []string
	if err := json.Unmarshal(a.Notmuch(t, "search", "--format=json", "--output=threads", "--", "subject:big"), &threads); err != nil || len(threads) != 1 {
		t.Fatalf("threads %q %v", threads, err)
	}
	return strings.TrimPrefix(threads[0], "thread:"), ids
}

// countingNotmuch is a notmuch that counts its `tag` runs.
func countingNotmuch(t *testing.T) (bin string, count func() int) {
	t.Helper()
	real, err := exec.LookPath("notmuch")
	if err != nil {
		t.Skip("no notmuch")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := filepath.Join(dir, "notmuch")
	writeScript(t, script, "#!/bin/sh\necho \"$1\" >>"+log+"\nexec "+real+" \"$@\"\n")
	return script, func() int {
		b, _ := os.ReadFile(log)
		return strings.Count(string(b), "tag\n")
	}
}

// largeThread is a tag fixture whose personal inbox has a thread of
// maxDeskIDs messages: its row on the desk's Inbox, and a reply that came
// after that render. count is countingNotmuch's, and inbox how many of the
// thread's messages are in the inbox.
func largeThread(t *testing.T) (f tagFixture, r listRow, ids []string, late string, count func() int, inbox func() string) {
	t.Helper()
	bin, count := countingNotmuch(t)
	f = tagFixtureOn(t, bin)
	// No bound on a write: it would take in notmuch's own time over this
	// many messages, which is the machine's. What these hold is that an
	// action is one run; TestTagDeadline has the bound.
	f.s.TagTimeout = time.Hour
	p := f.env.Account(t, "personal")
	thread, ids := bigThread(t, p, maxDeskIDs)
	r = find(t, rows(t, f.s, "/"), "big")
	if r.Thread != thread || len(r.ThreadIDs) != maxDeskIDs {
		t.Fatalf("row %s with %d ids", r.Thread, len(r.ThreadIDs))
	}
	late = addReply(t, p, ids[0], "big-late@thread.example")
	inbox = func() string {
		return strings.TrimSpace(string(p.Notmuch(t, "count", "--exclude=false", "--", "thread:"+thread+" and tag:inbox")))
	}
	return f, r, ids, late, count, inbox
}

// A thread of maxDeskIDs messages is one write from the desk: the ids the
// page rendered, one notmuch run, one undo entry; a reply that came after
// the render is left as it is. A test an action, since each is seconds of
// notmuch's own time.
func TestTagLargeThreadArchive(t *testing.T) {
	t.Parallel()
	tagLargeThread(t, "archive", "")
}

func TestTagLargeThreadSpam(t *testing.T) {
	t.Parallel()
	tagLargeThread(t, "spam", "spam")
}

func TestTagLargeThreadTrash(t *testing.T) {
	t.Parallel()
	tagLargeThread(t, "trash", "trash")
}

// tagLargeThread is action on a large thread and its undo; tag is what it
// adds, "" for nothing.
func tagLargeThread(t *testing.T, action, tag string) {
	t.Helper()
	f, r, _, late, count, inbox := largeThread(t)
	p := f.env.Account(t, "personal")
	before, ring := count(), len(f.s.undo.entries)
	w := post(f.s, form("account", "personal", "ids", strings.Join(escapeIDs(r.ThreadIDs), " "), "action", action))
	var resp tagResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || len(resp.IDs) != maxDeskIDs || resp.ID == "" {
		t.Fatalf("%s: %d, %d ids, undo id %q", action, w.Code, len(resp.IDs), resp.ID)
	}
	if n := count() - before; n != 1 {
		t.Errorf("%s: %d notmuch tag runs, want 1", action, n)
	}
	if len(f.s.undo.entries) != ring+1 {
		t.Errorf("%s: %d undo entries added", action, len(f.s.undo.entries)-ring)
	}
	// Only the late reply is still in the inbox.
	if inbox() != "1" || !has(t, p, late, "inbox") || has(t, p, late, "spam") || has(t, p, late, "trash") {
		t.Fatalf("%s: %s in the inbox, the late reply's tags %v", action, inbox(), tagsOf(t, p, late))
	}
	if tag != "" {
		if n := strings.TrimSpace(string(p.Notmuch(t, "count", "--exclude=false", "--", "subject:big and tag:"+tag))); n != fmt.Sprint(maxDeskIDs) {
			t.Fatalf("%s reached %s", action, n)
		}
	}
	before = count()
	u := tagOK(t, f.s, form("action", "undo", "id", resp.ID))
	if u.Undid != action || len(u.IDs) != maxDeskIDs || count()-before != 1 {
		t.Fatalf("undo %s: %d ids, %d runs", action, len(u.IDs), count()-before)
	}
	if inbox() != fmt.Sprint(maxDeskIDs+1) || strings.TrimSpace(string(p.Notmuch(t, "count", "--exclude=false", "--", "subject:big and (tag:spam or tag:trash)"))) != "0" {
		t.Fatalf("undo %s left %s in the inbox", action, inbox())
	}
	if got := f.sync.noted("personal"); len(got) != 2*maxDeskIDs {
		t.Fatalf("NoteWrite saw %d ids", len(got))
	}
}

// A thread stands for nothing: alone it is refused, and so is a write of
// more than maxDeskIDs ids or of a body past its bound, nothing written.
func TestTagLargeThreadRefused(t *testing.T) {
	t.Parallel()
	f, r, ids, late, count, inbox := largeThread(t)

	// A thread alone, for any action, writes nothing.
	for action := range tagActions {
		if w := post(f.s, form("account", "personal", "thread", r.Thread, "action", action)); w.Code != http.StatusBadRequest ||
			strings.TrimSpace(w.Body.String()) != `{"ok":false,"error":"a write names messages, not a thread"}` {
			t.Fatalf("%s by thread: %d %s", action, w.Code, w.Body)
		}
	}
	// One more id than a write takes: refused whole.
	if w := post(f.s, form("account", "personal", "ids", esc(append(slices.Clone(ids), late)...), "action", "archive")); w.Code != http.StatusBadRequest {
		t.Fatalf("%d ids: %d", maxDeskIDs+1, w.Code)
	}
	if n := count(); n != 0 || inbox() != fmt.Sprint(maxDeskIDs+1) || len(f.sync.noted("personal")) != 0 {
		t.Fatalf("a refused write wrote: %d runs, %s in the inbox", n, inbox())
	}

	// Past what a body holds: a plain refusal, nothing written.
	huge := strings.Repeat(strings.Repeat("x", 900)+" ", maxDeskBody/900+1)
	before := count()
	if w := post(f.s, form("account", "personal", "ids", huge, "action", "archive")); w.Code != http.StatusRequestEntityTooLarge ||
		strings.TrimSpace(w.Body.String()) != `{"ok":false,"error":"too many messages for one write"}` {
		t.Fatalf("huge body: %d %s", w.Code, w.Body)
	}
	if count() != before {
		t.Fatal("an oversized write ran notmuch")
	}

	// The phone's cap is its own: 500, and past it nothing.
	h := f.s.PhoneHandler(pairedPhone())
	if w := phonePost(h, "/tag", form("account", "personal", "ids", esc(ids[:maxTagIDs+1]...), "action", "archive")); w.Code != http.StatusBadRequest {
		t.Fatalf("phone %d ids: %d %s", maxTagIDs+1, w.Code, w.Body)
	}
	if w := phonePost(h, "/tag", form("account", "personal", "ids", esc(ids[:maxTagIDs]...), "action", "archive")); w.Code != http.StatusOK {
		t.Fatalf("phone %d ids: %d %s", maxTagIDs, w.Code, w.Body)
	}
}

// A Starred row's matched ids are only the flagged messages; archive and
// trash must still act on the whole thread (data-thread-ids).
func TestListArchiveActsOnWholeThread(t *testing.T) {
	t.Parallel()
	f := newTagFixture(t)
	p := f.env.Account(t, "personal")
	cabin2 := "CAJm4kR9-cabin-2@mail.gmail.com"
	all := []string{cabin1Tag, cabin2, cabin3Tag}
	for _, id := range all {
		p.Notmuch(t, "tag", "+inbox", "--", testmail.QuoteID(id))
	}
	p.Notmuch(t, "tag", "+flagged", "--", testmail.QuoteID(cabin1Tag))

	r := find(t, rows(t, f.s, "/starred"), "Cabin weekend")
	if !slices.Equal(r.MsgIDs, []string{cabin1Tag}) {
		t.Fatalf("matched ids %q", r.MsgIDs)
	}
	if got := slices.Sorted(slices.Values(r.ThreadIDs)); !slices.Equal(got, slices.Sorted(slices.Values(all))) {
		t.Fatalf("thread ids %q", r.ThreadIDs)
	}
	tagOK(t, f.s, form("account", "personal", "ids", esc(r.ThreadIDs...), "action", "archive", "thread", r.Thread))
	for _, id := range all {
		if has(t, p, id, "inbox") {
			t.Errorf("%s still in inbox", id)
		}
	}
	if !has(t, p, cabin1Tag, "flagged") {
		t.Error("archive unstarred")
	}

	// A trashed message in the thread is left out of the row's ids, so a
	// whole-thread trash can't name it (or a spam one) again.
	p.Notmuch(t, "tag", "+trash", "--", testmail.QuoteID(cabin2))
	r = find(t, rows(t, f.s, "/starred"), "Cabin weekend")
	if slices.Contains(r.ThreadIDs, cabin2) || len(r.ThreadIDs) != 2 {
		t.Fatalf("thread ids with a trashed message: %q", r.ThreadIDs)
	}
}

const (
	cabin1Tag = "CAH7x2Lq-cabin-1@mail.ortega.example"
	cabin3Tag = "b7e1c0d2-44aa-4c1e-9d3e-cabin3@fastmail.example"
)
